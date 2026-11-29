package plex

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/braedonsaunders/ether/internal/frontend"
	"github.com/braedonsaunders/ether/internal/frontends/plex/model"
	"github.com/go-chi/chi/v5"
)

type pluginShelfTestExperience struct {
	*kindVideoHubExperience
	read func(context.Context, *frontend.Viewer, frontend.Device, string, string) ([]frontend.Row, error)
}

func (e *pluginShelfTestExperience) PluginLibraryRows(ctx context.Context, v *frontend.Viewer, dev frontend.Device, view, tab string) ([]frontend.Row, error) {
	return e.read(ctx, v, dev, view, tab)
}

func TestPluginShelfReadFailureIsRetryable(t *testing.T) {
	movie := frontend.Title{Key: frontend.MovieKey(100), Type: frontend.TypeMovie, Title: "Healthy Movie", Year: 2025}
	base := testServerDeps{
		Catalog: &fakeCatalog{titles: map[frontend.RatingKey]frontend.Title{movie.Key: movie}},
		Recommender: &multiLibraryRecommender{
			budget: 10,
			bySection: map[int][]frontend.Hub{
				1: {{ID: "movie.featured", Title: "Healthy Movies", Type: frontend.TypeMovie, Items: []frontend.Title{movie}, Promoted: true}},
			},
		},
	}
	var readErr error
	exp := &revisionedPluginShelfExperience{pluginShelfTestExperience: &pluginShelfTestExperience{
		kindVideoHubExperience: &kindVideoHubExperience{Experience: base.experienceService()},
		read: func(context.Context, *frontend.Viewer, frontend.Device, string, string) ([]frontend.Row, error) {
			if readErr != nil {
				return nil, fmt.Errorf("read plugin row: %w", readErr)
			}
			return []frontend.Row{{ID: "plugin:9:shelf:featured", Title: "Featured", Items: kindClipItems()}}, nil
		},
	}}
	srv := newTestServer(testServerDeps{Experience: exp})
	defer srv.Close()
	serve := func(path string) *httptest.ResponseRecorder {
		rr := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		ctx := withRequest(req.Context(), &Request{User: &ownerUser, Format: model.JSON})
		rctx := chi.NewRouteContext()
		rctx.URLParams.Add("section", "9")
		req = req.WithContext(context.WithValue(ctx, chi.RouteCtxKey, rctx))
		switch req.URL.Path {
		case "/hubs/sections/9":
			srv.handleSectionHubs(rr, req)
		case "/hubs/items":
			srv.handleHubItems(rr, req)
		default:
			srv.handlePromotedHubs(rr, req)
		}
		return rr
	}
	for _, tc := range []struct {
		err        error
		status     int
		retryAfter string
	}{
		{frontend.ErrNotAvailable, http.StatusServiceUnavailable, "1"},
		{frontend.ErrNotFound, http.StatusNotFound, ""},
		{frontend.ErrForbidden, http.StatusForbidden, ""},
		{frontend.ErrUnauthorized, http.StatusUnauthorized, ""},
	} {
		readErr = tc.err
		for _, path := range []string{"/hubs/sections/9", "/hubs/items?identifier=plugin:9:shelf:featured&contentDirectoryID=9", "/hubs/promoted?contentDirectoryID=9"} {
			rr := serve(path)
			if rr.Code != tc.status || rr.Header().Get("Retry-After") != tc.retryAfter {
				t.Errorf("%s, %v: status = %d, headers = %v", path, tc.err, rr.Code, rr.Header())
			}
		}
	}

	readErr = frontend.ErrNotAvailable
	const combined = "/hubs/promoted?contentDirectoryID=1,9"
	if rr := serve(combined); rr.Code != http.StatusOK || rr.Header().Get("Retry-After") != "" || !strings.Contains(rr.Body.String(), "Healthy Movie") {
		t.Fatalf("combined Home: status=%d headers=%v body=%s", rr.Code, rr.Header(), rr.Body.String())
	}
	readErr = nil
	if rr := serve(combined); rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), "Opening Cut") {
		t.Fatalf("combined Home after recovery: status=%d body=%s", rr.Code, rr.Body.String())
	}
}

func TestPluginShelfReadsShareWorkAndCancelIndependently(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		srv := newTestServer(testServerDeps{})
		defer srv.Close()
		var calls atomic.Int32
		release := make(chan struct{})
		exp := &pluginShelfTestExperience{read: func(ctx context.Context, _ *frontend.Viewer, _ frontend.Device, _, _ string) ([]frontend.Row, error) {
			calls.Add(1)
			select {
			case <-release:
				return []frontend.Row{{ID: "featured"}}, nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}}
		first, cancel := context.WithCancel(t.Context())
		defer cancel()
		pr := &Request{User: &ownerUser, ClientID: "plexamp"}
		start := func(ctx context.Context, pr *Request) <-chan error {
			done := make(chan error, 1)
			go func() {
				_, _, err := srv.readPluginShelfRows(ctx, pr, Section{ID: 9}, exp, nil)
				done <- err
			}()
			return done
		}
		firstDone := start(first, pr)
		synctest.Wait()
		secondDone := start(t.Context(), pr)
		otherClient := *pr
		otherClient.ClientID = "another-plexamp"
		otherDone := start(t.Context(), &otherClient)
		synctest.Wait()
		if got := calls.Load(); got != 2 {
			t.Errorf("row reads = %d, want one per client scope", got)
		}
		cancel()
		if err := <-firstDone; !errors.Is(err, context.Canceled) {
			t.Errorf("canceled caller: %v", err)
		}
		close(release)
		for _, done := range []<-chan error{secondDone, otherDone} {
			if err := <-done; err != nil {
				t.Errorf("remaining caller: %v", err)
			}
		}
	})
}

type revisionedPluginShelfExperience struct {
	*pluginShelfTestExperience
	revision string
}

func (e *revisionedPluginShelfExperience) HomeRevision(context.Context, *frontend.User) (frontend.HomeRevision, bool, error) {
	return frontend.HomeRevision{Viewer: e.revision}, true, nil
}

func TestPluginShelfSaturationUsesLastGoodRows(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const rowID = "plugin:9:shelf:featured"
		exp := &revisionedPluginShelfExperience{pluginShelfTestExperience: &pluginShelfTestExperience{
			kindVideoHubExperience: &kindVideoHubExperience{Experience: frontend.NoopExperience()},
			read: func(ctx context.Context, _ *frontend.Viewer, _ frontend.Device, view, _ string) ([]frontend.Row, error) {
				if view == "9" {
					return []frontend.Row{{ID: rowID, Items: kindClipItems()}}, nil
				}
				<-ctx.Done()
				return nil, ctx.Err()
			},
		}}
		srv := newTestServer(testServerDeps{Experience: exp})
		defer srv.Close()
		pr := &Request{User: &ownerUser, ClientID: "plexamp"}
		if rows, stale, err := srv.readPluginShelfRows(t.Context(), pr, Section{ID: 9}, exp, nil); len(rows) != 1 || stale || err != nil {
			t.Fatalf("prime snapshot: rows=%d stale=%v err=%v", len(rows), stale, err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		for i := range pluginShelfMaxConcurrentReads {
			go func() {
				_, _, _ = srv.readPluginShelfRows(ctx, pr, Section{ID: 10 + i}, exp, nil)
			}()
		}
		synctest.Wait()
		if _, _, err := srv.readPluginShelfRows(ctx, pr, Section{ID: 10 + pluginShelfMaxConcurrentReads}, exp, nil); !errors.Is(err, frontend.ErrNotAvailable) {
			t.Fatalf("cold shelf at capacity: %v", err)
		}
		rows, stale, err := srv.readPluginShelfRows(ctx, pr, Section{ID: 9}, exp, []string{rowID})
		if err != nil || !stale || len(rows) != 1 || rows[0].ID != rowID {
			t.Fatalf("primed shelf at capacity: rows=%d stale=%v err=%v", len(rows), stale, err)
		}
	})
}

func TestPluginShelfUsesRecentRowsDuringSlowRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		exp := &revisionedPluginShelfExperience{pluginShelfTestExperience: &pluginShelfTestExperience{
			kindVideoHubExperience: &kindVideoHubExperience{Experience: frontend.NoopExperience()},
		}, revision: "initial"}
		srv := newTestServer(testServerDeps{Experience: exp})
		defer srv.Close()
		var slow atomic.Bool
		var recovered atomic.Bool
		exp.read = func(ctx context.Context, _ *frontend.Viewer, _ frontend.Device, _, _ string) ([]frontend.Row, error) {
			if slow.Load() {
				<-ctx.Done()
				return nil, ctx.Err()
			}
			items := kindClipItems()
			if recovered.Load() {
				items[0].Title = "Fresh Cut"
			}
			sibling := kindClipItems()
			sibling[0].Title = "Sibling Cut"
			return []frontend.Row{
				{ID: "plugin:9:shelf:featured", Title: "Featured", Items: items},
				{ID: "plugin:9:shelf:sibling", Title: "Sibling", Items: sibling},
			}, nil
		}
		pr := &Request{User: &ownerUser, ClientID: "plexamp", Format: model.JSON}
		sec := Section{ID: 9}
		candidates := []string{"plugin:9:shelf:featured"}
		if rows, stale, err := srv.readPluginShelfRows(t.Context(), pr, sec, exp, nil); len(rows) != 2 || stale || err != nil {
			t.Fatalf("prime snapshot: rows=%d stale=%v err=%v", len(rows), stale, err)
		}
		slow.Store(true)
		rr := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/hubs/items?identifier=plugin:9:shelf:featured&contentDirectoryID=9", nil)
		srv.handleHubItems(rr, req.WithContext(withRequest(t.Context(), pr)))
		if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), "Opening Cut") {
			t.Fatalf("slow shelf: status=%d body=%s", rr.Code, rr.Body.String())
		}
		srv.emittedHubMu.Lock()
		remembered := len(srv.emittedHubs)
		srv.emittedHubMu.Unlock()
		if remembered != 0 {
			t.Fatalf("stale response renewed %d advertised shelves", remembered)
		}

		srv.shelfMu.Lock()
		cuts, generations := len(srv.shelfCuts), len(srv.shelfGenerations)
		srv.shelfMu.Unlock()
		if cuts != 0 || generations != 0 {
			t.Fatalf("stale response stored %d cuts and %d generations", cuts, generations)
		}

		exp.revision = "changed"
		if rows, stale, err := srv.readPluginShelfRows(t.Context(), pr, sec, exp, candidates); len(rows) != 0 || stale || !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("changed revision: rows=%d stale=%v err=%v", len(rows), stale, err)
		}
		exp.revision = "initial"
		time.Sleep(pluginShelfLastGoodTTL)
		if rows, stale, err := srv.readPluginShelfRows(t.Context(), pr, sec, exp, candidates); len(rows) != 0 || stale || !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("expired snapshot: rows=%d stale=%v err=%v", len(rows), stale, err)
		}
		recovered.Store(true)
		slow.Store(false)
		rr = httptest.NewRecorder()
		srv.handleHubItems(rr, req.WithContext(withRequest(t.Context(), pr)))
		if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), "Fresh Cut") || strings.Contains(rr.Body.String(), "Sibling Cut") {
			t.Fatalf("recovered shelf: status=%d body=%s", rr.Code, rr.Body.String())
		}
		srv.emittedHubMu.Lock()
		remembered = len(srv.emittedHubs)
		srv.emittedHubMu.Unlock()
		if remembered != 1 {
			t.Fatalf("continuation remembered %d shelves, want only the requested one", remembered)
		}

		req = httptest.NewRequest(http.MethodGet, "/hubs/items?identifier=plugin:9:shelf:featured@9", nil)
		rr = httptest.NewRecorder()
		srv.handleHubItems(rr, req.WithContext(withRequest(t.Context(), pr)))
		if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), "Fresh Cut") {
			t.Fatalf("suffixed continuation without section scope: status=%d body=%s", rr.Code, rr.Body.String())
		}
		restricted := *pr.User
		restricted.IsOwner = false
		restricted.AllowedLibraries = []frontend.LibraryID{1}
		restrictedRequest := *pr
		restrictedRequest.User = &restricted
		rr = httptest.NewRecorder()
		srv.handleHubItems(rr, req.WithContext(withRequest(t.Context(), &restrictedRequest)))
		if rr.Code != http.StatusOK || strings.Contains(rr.Body.String(), "Fresh Cut") {
			t.Fatalf("disallowed continuation: status=%d body=%s", rr.Code, rr.Body.String())
		}
	})
}

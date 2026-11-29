package plex

import (
	"context"
	"errors"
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
	exp := &pluginShelfTestExperience{
		kindVideoHubExperience: &kindVideoHubExperience{Experience: frontend.NoopExperience()},
		read: func(context.Context, *frontend.Viewer, frontend.Device, string, string) ([]frontend.Row, error) {
			return nil, frontend.ErrNotAvailable
		},
	}
	srv := newTestServer(testServerDeps{Experience: exp})
	defer srv.Close()
	for _, path := range []string{"/hubs/sections/9", "/hubs/items?identifier=plugin:9:shelf:featured&contentDirectoryID=9"} {
		rr := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		ctx := withRequest(req.Context(), &Request{User: &ownerUser, Format: model.JSON})
		rctx := chi.NewRouteContext()
		rctx.URLParams.Add("section", "9")
		req = req.WithContext(context.WithValue(ctx, chi.RouteCtxKey, rctx))
		if req.URL.Path == "/hubs/sections/9" {
			srv.handleSectionHubs(rr, req)
		} else {
			srv.handleHubItems(rr, req)
		}
		if rr.Code != http.StatusServiceUnavailable || rr.Header().Get("Retry-After") == "" {
			t.Errorf("%s: status = %d, headers = %v, want retryable 503", path, rr.Code, rr.Header())
		}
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

func TestPluginShelfUsesRecentRowsDuringSlowRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		exp := &revisionedPluginShelfExperience{pluginShelfTestExperience: &pluginShelfTestExperience{
			kindVideoHubExperience: &kindVideoHubExperience{Experience: frontend.NoopExperience()},
		}, revision: "initial"}
		srv := newTestServer(testServerDeps{Experience: exp})
		defer srv.Close()
		var slow atomic.Bool
		exp.read = func(ctx context.Context, _ *frontend.Viewer, _ frontend.Device, _, _ string) ([]frontend.Row, error) {
			if slow.Load() {
				<-ctx.Done()
				return nil, ctx.Err()
			}
			return []frontend.Row{{ID: "plugin:9:shelf:featured", Title: "Featured", Items: kindClipItems()}}, nil
		}
		pr := &Request{User: &ownerUser, ClientID: "plexamp", Format: model.JSON}
		sec := Section{ID: 9}
		candidates := []string{"plugin:9:shelf:featured"}
		if rows, stale, err := srv.readPluginShelfRows(t.Context(), pr, sec, exp, nil); len(rows) != 1 || stale || err != nil {
			t.Fatalf("prime snapshot: rows=%d stale=%v err=%v", len(rows), stale, err)
		}
		slow.Store(true)
		start := time.Now()
		rr := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/hubs/items?identifier=plugin:9:shelf:featured&contentDirectoryID=9", nil)
		srv.handleHubItems(rr, req.WithContext(withRequest(t.Context(), pr)))
		if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), "Opening Cut") || time.Since(start) != pluginShelfFallbackAfter {
			t.Fatalf("slow shelf: status=%d elapsed=%s body=%s", rr.Code, time.Since(start), rr.Body.String())
		}
		srv.emittedHubMu.Lock()
		remembered := len(srv.emittedHubs)
		srv.emittedHubMu.Unlock()
		if remembered != 0 {
			t.Fatalf("stale response renewed %d advertised shelves", remembered)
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
	})
}

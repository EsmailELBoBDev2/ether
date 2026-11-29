package plex

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"testing/synctest"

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
	srv := newTestServer(testServerDeps{})
	defer srv.Close()
	synctest.Test(t, func(t *testing.T) {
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
				_, err := srv.readPluginShelfRows(ctx, pr, Section{ID: 9}, exp)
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

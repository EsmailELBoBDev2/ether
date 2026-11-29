package plex

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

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

package app

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/frontend/kit/route"
	"github.com/braedonsaunders/ether/internal/operatorpolicy"
	"github.com/braedonsaunders/ether/internal/plugins/remote"
)

func TestOperatorPolicyDisablesUpdatesAndCacheWarming(t *testing.T) {
	t.Setenv(operatorpolicy.DisableEnv, "updates,cache.persistent")
	a := testUpdateApp(t)
	cfg, err := config.Open(a.opts.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	a.cfg = cfg
	a.initUpdates()
	if a.updates != nil {
		t.Fatal("disabled updater started")
	}
	warming := &route.Mux{}
	a.registerWarmingControls(warming)
	for path, h := range map[string]http.Handler{"/check": a.updatesHandler(), "/apply": a.updatesHandler(), "/warming": warming} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("POST", path, nil))
		if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "operator_policy") {
			t.Errorf("POST %s: %d %s", path, rec.Code, rec.Body)
		}
	}
}

func TestOperatorPolicyOmitsLiveTVServiceAndPluginTabs(t *testing.T) {
	t.Setenv(operatorpolicy.DisableEnv, operatorpolicy.LiveTV)
	cfg, err := config.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	a := &App{cfg: cfg}
	if err := a.buildLiveTV(); err != nil || a.livetv != nil || a.onair != nil {
		t.Fatalf("disabled Live TV started: %v", err)
	}
	if cfg.Read().LiveTV.AppsOffered() || (surfaceLiveTV{app: a}).appsOffered() {
		t.Fatal("Live TV is advertised")
	}
	if got := a.pluginLiveService(); got != nil {
		t.Fatal("plugin library live routes have an active service")
	}
}

func TestOperatorPolicyManagedStartup(t *testing.T) {
	t.Setenv(operatorpolicy.DisableEnv, "livetv,plugins.code,video-encode")
	t.Setenv(operatorpolicy.DebridKindsEnv, "torbox")
	t.Cleanup(func() { config.SetDebridKindAllowedFunc(nil) })
	a, err := New(t.Context(), Options{
		DataDir: t.TempDir(), Logger: quietLog(),
		FixtureTranscoder: &operabilityTranscoder{max: 1},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.Close)
	if a.livetv != nil || a.onair != nil || a.pluginsRT == nil || a.pluginsRT.studio != nil {
		t.Fatal("disabled Live TV or Studio was started")
	}
	if config.DebridKindAllowed(config.DebridRealDebrid) || !config.DebridKindAllowed(config.DebridTorBox) {
		t.Fatal("debrid provider registry hook was not configured")
	}
	for _, d := range a.extendRT.registry.List() {
		if d.ID == "livetv" {
			t.Fatal("Live TV descriptor was published")
		}
	}
	for _, route := range []string{"/ether/api/livetv/channels", "/ether/api/plugins/studio/projects"} {
		req := httptest.NewRequest("GET", route, nil)
		req.RemoteAddr = "127.0.0.1:1234"
		rec := httptest.NewRecorder()
		a.Handler().ServeHTTP(rec, req)
		if rec.Code < 400 {
			t.Errorf("disabled route %s returned %d", route, rec.Code)
		}
	}
	for _, path := range []string{remote.HostPath, remote.TunnelPath, remote.PairExchangePath} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		rec := httptest.NewRecorder()
		a.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "operator_policy") {
			t.Errorf("disabled plugin route %s: %d %s", path, rec.Code, rec.Body)
		}
	}
}

package app

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/frontend/kit/route"
	"github.com/braedonsaunders/ether/internal/operatorpolicy"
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

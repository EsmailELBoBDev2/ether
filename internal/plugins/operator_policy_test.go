package plugins

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/braedonsaunders/ether/internal/operatorpolicy"
)

func TestOperatorPolicyDisablesMarketplace(t *testing.T) {
	t.Setenv(operatorpolicy.DisableEnv, "plugins.marketplace")
	policy, _, err := operatorpolicy.Load()
	if err != nil {
		t.Fatal(err)
	}
	h := (&Manager{deps: Deps{OperatorPolicy: policy}}).Handler()
	for _, entry := range []struct{ method, path string }{
		{"GET", "/catalogue"}, {"POST", "/catalogue/refresh"}, {"POST", "/install/preview"}, {"POST", "/install"},
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(entry.method, entry.path, strings.NewReader(`{"kind":"catalogue","id":"sample"}`)))
		if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "operator_policy") {
			t.Errorf("%s %s: %d %s", entry.method, entry.path, rec.Code, rec.Body)
		}
	}
}

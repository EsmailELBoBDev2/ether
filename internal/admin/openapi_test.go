package admin

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/braedonsaunders/ether/internal/frontend/kit/route"
	"github.com/braedonsaunders/ether/internal/identity"
)

func TestOpenAPITokenScopes(t *testing.T) {
	routes := []route.Route{
		{Method: http.MethodGet, Pattern: ownerAPISpecPath},
		{Method: http.MethodGet, Pattern: "/api/status/{name}"},
		{Method: http.MethodGet, Pattern: "/api/config/{section}"},
		{Method: http.MethodPatch, Pattern: "/api/config/{section}"},
		{Method: http.MethodGet, Pattern: "/api/owner-api-tokens"},
	}
	type operation struct {
		Parameters []struct {
			Name   string
			Schema struct{ Enum []string }
		}
	}
	for _, scope := range []string{"", identity.ScopeRead, identity.ScopeFull} {
		t.Run("scope="+scope, func(t *testing.T) {
			var spec struct {
				Paths map[string]map[string]operation
			}
			if err := json.Unmarshal(buildOpenAPI("test", routes, scope), &spec); err != nil {
				t.Fatal(err)
			}
			if _, ok := spec.Paths["/ether"+ownerAPISpecPath]["get"]; !ok {
				t.Fatal("reference download is missing")
			}
			_, managesTokens := spec.Paths["/ether/api/owner-api-tokens"]["get"]
			if want := scope == ""; managesTokens != want {
				t.Errorf("token management listed = %v, want %v", managesTokens, want)
			}
			_, patchesConfig := spec.Paths["/ether/api/config/{section}"]["patch"]
			if want := scope != identity.ScopeRead; patchesConfig != want {
				t.Errorf("config PATCH listed = %v, want %v", patchesConfig, want)
			}

			operations := []struct {
				method, path, parameter, value string
				want                           bool
			}{
				{"get", "/api/status/{name}", "name", "catalog", true},
				{"get", "/api/status/{name}", "name", "hwaccel", scope == identity.ScopeFull},
				{"get", "/api/config/{section}", "section", "transcode", scope == identity.ScopeFull},
				{"patch", "/api/config/{section}", "section", "transcode", false},
				{"patch", "/api/config/{section}", "section", "quality", scope == identity.ScopeFull},
				{"get", "/api/config/{section}", "section", "usenet", false},
			}
			if scope == "" {
				return // Console access does not use the token policy.
			}
			for _, tc := range operations {
				listed := false
				for _, param := range spec.Paths["/ether"+tc.path][tc.method].Parameters {
					if param.Name != tc.parameter {
						continue
					}
					for _, value := range param.Schema.Enum {
						listed = listed || value == tc.value
					}
				}
				if listed != tc.want {
					t.Errorf("%s %s (%s) listed = %v, want %v", tc.method, tc.path, tc.value, listed, tc.want)
				}
			}
		})
	}
}

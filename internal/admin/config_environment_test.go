package admin_test

import (
	"encoding/json"
	"github.com/braedonsaunders/ether/internal/operatorpolicy"
	"net/http"
	"slices"
	"strconv"
	"testing"

	"github.com/braedonsaunders/ether/internal/admin"
	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/tmdb"
	"github.com/braedonsaunders/ether/internal/tvdb"
)

func TestEnvironmentLocksPreserveSavedSettings(t *testing.T) {
	t.Setenv(tmdb.APIKeyEnv, "env-tmdb")
	t.Setenv(tvdb.APIKeyEnv, "env-tvdb")
	t.Setenv(config.TrustedProxiesEnv, "10.42.0.1")
	store := newStore(t, func(c *config.Config) {
		seededConfig(c)
		c.Catalog.TVDBKey = "saved-tvdb"
		c.Server.TrustedProxyCIDRs = []string{"192.168.0.1"}
	})
	h := admin.NewHandler(admin.Deps{Config: store, IsOwnerToken: storedOwner(store)})
	for _, tc := range []struct {
		section, field, variable string
		value                    any
	}{
		{"catalog", "tmdbKey", tmdb.APIKeyEnv, ""},
		{"catalog", "tvdbKey", tvdb.APIKeyEnv, "other"},
		{"server", "trustedProxyCIDRs", config.TrustedProxiesEnv, []string{"192.168.0.2"}},
	} {
		t.Run(tc.variable, func(t *testing.T) {
			patch, _ := json.Marshal(map[string]any{tc.field: tc.value})
			target := "/ether/api/config"
			assertLocked := func(method, path, body string) {
				t.Helper()
				rec := serve(h, req(method, path, body))
				var result struct {
					Error struct{ Fields []admin.FieldError }
				}
				decode(t, rec, &result)
				fields := result.Error.Fields
				if rec.Code != http.StatusBadRequest || len(fields) != 1 ||
					fields[0].Field != tc.section+"."+tc.field ||
					fields[0].Message != "set by environment ("+tc.variable+")" {
					t.Fatalf("expected field lock, got %d %s", rec.Code, rec.Body)
				}
			}
			assertLocked(http.MethodPatch, target+"/"+tc.section, string(patch))
			var env struct{ Config map[string]json.RawMessage }
			decode(t, serve(h, req(http.MethodGet, target, "")), &env)
			env.Config[tc.section] = mustReplace(t, env.Config[tc.section], tc.field, tc.value)
			body, _ := json.Marshal(env.Config)
			assertLocked(http.MethodPut, target, string(body))
		})
	}
	rec := serve(h, req(http.MethodPatch, "/ether/api/config/catalog", `{"minVotes":42,"tmdbDisabled":true}`))
	if rec.Code != http.StatusOK {
		t.Fatalf("unrelated edits should work: %d %s", rec.Code, rec.Body)
	}
	got := store.Get()
	if got.Catalog.TMDBKey != "tmdb-key" || got.Catalog.TVDBKey != "saved-tvdb" ||
		len(got.Server.TrustedProxyCIDRs) != 1 || got.Server.TrustedProxyCIDRs[0] != "192.168.0.1" ||
		got.Catalog.MinVotes != 42 || !got.Catalog.TMDBDisabled {
		t.Fatal("saved fallbacks or editable settings changed unexpectedly")
	}
}

func TestReleaseHealthEnvironmentLocks(t *testing.T) {
	t.Setenv(config.ReleaseBlocklistURLsEnv, "https://operator.example/list")
	t.Setenv(config.ReleaseHealthHubURLEnv, "http://operator-hub.internal")
	for _, disabled := range []bool{false, true} {
		t.Run(strconv.FormatBool(disabled), func(t *testing.T) {
			if disabled {
				t.Setenv(operatorpolicy.DisableEnv, operatorpolicy.OwnerReleaseBlocklists)
			}
			store := newStore(t, seededConfig)
			h := admin.NewHandler(admin.Deps{Config: store, IsOwnerToken: storedOwner(store)})
			const path = "/ether/api/config/usenet"
			rec := serve(h, req(http.MethodGet, path, ""))
			var got struct {
				Environment struct {
					Feeds       []string `json:"operatorReleaseBlocklistUrls"`
					Hub         string   `json:"operatorReleaseHealthHubUrl"`
					FeedsLocked bool     `json:"releaseBlocklistUrls"`
					HubLocked   bool     `json:"releaseHealthHubUrl"`
				}
			}
			decode(t, rec, &got)
			env := got.Environment
			if !env.HubLocked || env.FeedsLocked != disabled || env.Hub != "http://operator-hub.internal" ||
				!slices.Equal(env.Feeds, []string{"https://operator.example/list"}) {
				t.Fatalf("incorrect operator settings: %s", rec.Body)
			}
			rec = serve(h, req(http.MethodPatch, path, `{"releaseHealth":{"hubUrl":"https://replace.example"}}`))
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("environment hub could be changed: %d %s", rec.Code, rec.Body)
			}
			rec = serve(h, req(http.MethodPatch, path, `{"releaseHealth":{"blocklistUrls":["https://extra.example/list"]}}`))
			want := http.StatusOK
			if disabled {
				want = http.StatusBadRequest
			}
			if rec.Code != want {
				t.Fatalf("add owner feed: %d %s", rec.Code, rec.Body)
			}
			rec = serve(h, req(http.MethodPatch, path, `{"releaseHealth":{"lookup":true,"playEvents":true}}`))
			if rec.Code != http.StatusOK {
				t.Fatalf("opt-ins could not be set: %d %s", rec.Code, rec.Body)
			}
			effective, _ := store.UsenetReleaseHealth()
			wantURLs := []string{"https://operator.example/list"}
			if !disabled {
				wantURLs = append(wantURLs, "https://extra.example/list")
			}
			if !effective.Lookup || !effective.PlayEvents || effective.Report ||
				effective.HubURL != env.Hub || !slices.Equal(effective.BlocklistURLs, wantURLs) {
				t.Fatalf("unexpected effective config: %+v", effective)
			}
		})
	}
}

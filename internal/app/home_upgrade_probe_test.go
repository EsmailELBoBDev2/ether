package app

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/frontend"
	"github.com/braedonsaunders/ether/internal/frontend/frontendtest"
	"github.com/braedonsaunders/ether/internal/frontends/mediabrowser"
	"github.com/braedonsaunders/ether/internal/frontends/vela"
	"github.com/braedonsaunders/ether/internal/libraries"
	"github.com/braedonsaunders/ether/internal/plextv"
	"github.com/braedonsaunders/ether/internal/store"
)

func TestHomeUpgradeProbe(t *testing.T) {
	if os.Getenv("ETHER_HOME_UPGRADE_PROBE") == "" {
		t.Skip("manual")
	}
	for _, scale := range []int{1, 10} {
		t.Run(fmt.Sprint(scale), func(t *testing.T) {
			ctx := context.Background()
			dir := beta7Library(t, scale)
			path := filepath.Join(dir, "ether.db")
			store.CaptureCallSites(true)
			defer store.CaptureCallSites(false)
			stop := store.AccountSQLiteWork(path)
			defer stop()
			a := setupTestAppIn(t, dir, true, Options{}, nil)
			if err := a.users.SetOwner(ctx, plextv.Account{ID: 42, Username: "owner"}, "test-owner"); err != nil {
				t.Fatal(err)
			}
			for _, lib := range []struct {
				source string
				typ    core.MediaType
				pres   core.Presentations
			}{
				{"arr:radarr", core.TypeMovie, core.Presentations{Plex: &core.PlexPresentation{Base: "movie"}, MediaBrowser: &core.MediaBrowserPresentation{CollectionType: "movies"}, Vela: &core.VelaPresentation{Type: "movies"}}},
				{"arr:sonarr", core.TypeShow, core.Presentations{Plex: &core.PlexPresentation{Base: "show"}, MediaBrowser: &core.MediaBrowserPresentation{CollectionType: "tvshows"}, Vela: &core.VelaPresentation{Type: "shows"}}},
				{"local", core.TypeMovie, core.Presentations{Plex: &core.PlexPresentation{Base: "movie"}, MediaBrowser: &core.MediaBrowserPresentation{CollectionType: "movies"}, Vela: &core.VelaPresentation{Type: "movies"}}},
				{"local", core.TypeShow, core.Presentations{Plex: &core.PlexPresentation{Base: "show"}, MediaBrowser: &core.MediaBrowserPresentation{CollectionType: "tvshows"}, Vela: &core.VelaPresentation{Type: "shows"}}},
			} {
				if os.Getenv("PROBE_LIBS") == "" {
					break
				}
				sources := []string{lib.source}
				if lib.source == "local" {
					sources = []string{core.FolderSource(int64(len(lib.typ)))}
				}
				created, err := a.libraries.Create(ctx, lib.source+string(lib.typ), lib.typ, nil, "show", lib.pres, libraries.WithCatalogueSources(sources))
				if err != nil {
					t.Fatal(err)
				}
				source := lib.source
				if source == "local" {
					source = core.LocalCatalogueSource(created.ID)
				} else if _, err := a.db.ExecContext(ctx, `INSERT INTO arr_titles(source_id,arr_id,key,arr_url,data) SELECT ?,key,key,'','{"statistics":{"episodeFileCount":1}}' FROM catalog_titles WHERE type=?`, source, string(lib.typ)); err != nil {
					t.Fatal(err)
				}
				// Half of each type is in a library.
				if _, err := a.db.ExecContext(ctx, `INSERT INTO libraries_catalogue_members(source_id,key) SELECT ?,key FROM catalog_titles WHERE type=? AND key%2=0`, source, string(lib.typ)); err != nil {
					t.Fatal(err)
				}
				if err := a.catalog.RefreshLibraryMembership(ctx, source); err != nil {
					t.Fatal(err)
				}
				t.Logf("library %d %s sources=%v browse=%v", created.ID, created.Name, created.Sources, created.BrowseSources())
			}
			if os.Getenv("PROBE_HISTORY") != "" {
				owner, _ := a.users.Owner(ctx)
				for i := 1; i <= 40; i++ {
					if err := a.state.Scrobble(ctx, owner.ID, core.MovieKey(int64(i))); err != nil {
						t.Fatal(err)
					}
					if err := a.state.Scrobble(ctx, owner.ID, core.EpisodeKey(int64(i), 1, 1)); err != nil {
						t.Fatal(err)
					}
				}
				for i := 41; i <= 60; i++ {
					if err := a.state.Progress(ctx, owner.ID, core.MovieKey(int64(i)), 10*time.Minute, time.Hour, "paused"); err != nil {
						t.Fatal(err)
					}
					if err := a.state.Progress(ctx, owner.ID, core.EpisodeKey(int64(i), 1, 2), 10*time.Minute, time.Hour, "paused"); err != nil {
						t.Fatal(err)
					}
				}
			}
			if os.Getenv("PROBE_WORKERS") != "" {
				if err := a.personalize.Rebuild(ctx, &core.User{ID: -1}); err != nil {
					t.Logf("generic rebuild: %v", err)
				}
				owner, _ := a.users.Owner(ctx)
				if err := a.personalize.Rebuild(ctx, owner); err != nil {
					t.Logf("owner rebuild: %v", err)
				}
			}
			st := store.OnlineUpgrade(ctx, a.db)
			t.Logf("scale %d upgrade: %+v", scale, st)
			for _, b := range store.OnlineBackfills(ctx, a.db) {
				t.Logf("  backfill %+v", b)
			}
			owner, err := a.users.Owner(ctx)
			if err != nil {
				t.Fatal(err)
			}
			identity := frontendtest.Identity{
				ResolveFunc: func(context.Context, string) (*core.User, error) { return owner, nil },
				ResolveDeviceFunc: func(context.Context, string, core.Device) (*core.User, time.Time, error) {
					return owner, time.Time{}, nil
				},
			}
			mount := func(protocol core.Protocol, adapter frontend.Frontend) http.Handler {
				exp, err := a.newSurfaceExperience(protocol)
				if err != nil {
					t.Fatal(err)
				}
				inst, err := adapter.Mount(ctx, frontend.Host{Identity: identity, Sessions: frontendtest.Sessions{}, Experience: exp})
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = inst.Close(context.Background()) })
				return inst.Handler()
			}
			velaH := mount("vela", vela.Frontend{DB: a.db, ReplayKey: make([]byte, 32)})
			jfH := mount("jellyfin", mediabrowser.Jellyfin{MachineID: "probe"})
			routes := []struct {
				name string
				h    http.Handler
				path string
			}{
				{"plex", a.Handler(), "/hubs/promoted"},
				{"plex", a.Handler(), "/hubs"},
				{"vela", velaH, "/vela/v0/bootstrap"},
				{"jf", jfH, "/UserViews"},
				{"jf", jfH, "/Items/Latest"},
				{"jf", jfH, "/Shows/NextUp"},
			}
			if only := os.Getenv("PROBE_ROUTE"); only != "" {
				routes = slices.DeleteFunc(routes, func(r struct {
					name string
					h    http.Handler
					path string
				}) bool {
					return !strings.Contains(r.path, only)
				})
			}
			probe := func(phase string) {
				for _, route := range routes {
					for i := range 3 {
						before := store.SQLiteWork(path)
						rctx, qs := store.WithQueryStats(ctx)
						qs.TrackAllStatements()
						r := httptest.NewRequest(http.MethodGet, route.path, nil).WithContext(rctx)
						r.Header.Set("Accept", "application/json")
						r.Header.Set("X-Plex-Token", "test-owner")
						r.Header.Set("X-Plex-Client-Identifier", "probe-client")
						r.Header.Set("X-Plex-Product", "Plex Web")
						r.Header.Set("Authorization", "Bearer fixture")
						r.Header.Set("X-Emby-Token", "fixture")
						r.Header.Set("X-Emby-Device-Id", "probe-device")
						r.Header.Set("X-Vela-Device-Id", "probe-device")
						w := httptest.NewRecorder()
						started := time.Now()
						route.h.ServeHTTP(w, r)
						took := time.Since(started)
						after := store.SQLiteWork(path)
						var pages int64
						type cost struct {
							q     string
							pages int64
						}
						var costs []cost
						for q, c := range after {
							d := c.Pages - before[q].Pages
							if d > 0 {
								pages += d
								costs = append(costs, cost{q, d})
							}
						}
						sort.Slice(costs, func(i, j int) bool { return costs[i].pages > costs[j].pages })
						t.Logf("%s scale=%d %s %s #%d: %d partial=%q stmts=%d rows=%d pages=%d took=%s",
							phase, scale, route.name, route.path, i, w.Code, w.Header().Get("X-Ether-Home-Partial"), qs.Queries(), qs.Rows(), pages, took.Round(time.Millisecond))
						if w.Code != 200 {
							t.Logf("     body: %.300s", w.Body.String())
						}
						if i == 0 && os.Getenv("PROBE_STMTS") != "" {
							st := qs.Statements()
							sort.Slice(st, func(a, b int) bool { return st[a].Count > st[b].Count })
							for _, x := range st[:min(len(st), 12)] {
								q := strings.Join(strings.Fields(x.SQL), " ")
								if len(q) > 200 {
									q = q[:200]
								}
								t.Logf("     x%-5d rows=%-5d %s :: %s", x.Count, x.Rows, x.Site, q)
							}
						}
						if i == 0 && os.Getenv("PROBE_PAGES") != "" {
							for _, c := range costs[:min(len(costs), 6)] {
								q := strings.Join(strings.Fields(c.q), " ")
								if len(q) > 300 {
									q = q[:300]
								}
								t.Logf("     %6d pages  %s", c.pages, q)
							}
						}
					}
				}
			}
			probe("mid")
			if err := store.FinishOnlineUpgrade(ctx, a.db); err != nil {
				t.Fatal(err)
			}
			t.Logf("after: %+v", store.OnlineUpgrade(ctx, a.db))
			probe("after")
		})
	}
}

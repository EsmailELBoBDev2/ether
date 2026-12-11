package app

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	mbconform "github.com/braedonsaunders/ether/internal/conform/mediabrowser"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/frontend/kit/ids"
	"github.com/braedonsaunders/ether/internal/identity"
	"github.com/braedonsaunders/ether/internal/plextv"
	"github.com/braedonsaunders/ether/internal/store"
)

// ETHER_SEARCH_SCALE=1 runs the larger SQLite fixtures and the client search
// sweep. TMPDIR controls where their databases are created.
func TestPlezyMixedSearch(t *testing.T) {
	profiles := filepath.Join("..", "conform", "profiles", "jellyfin")
	protocol, err := mbconform.Load("jellyfin", profiles)
	if err != nil {
		t.Fatal(err)
	}
	requests := protocol.Corpus("plezy")
	if len(requests) != 1 {
		t.Fatal("expected the reported Plezy search request")
	}
	plezyPath := requests[0].Path
	scales := []int{400}
	if os.Getenv("ETHER_SEARCH_SCALE") == "1" {
		scales = append(scales, 1200, 2400)
	}
	for _, shows := range scales {
		t.Run(fmt.Sprint(shows), func(t *testing.T) {
			a := setupTestApp(t, true)
			ctx := context.Background()
			if err := a.users.SetOwner(ctx, plextv.Account{ID: 42, Username: "owner"}, "owner-token"); err != nil {
				t.Fatal(err)
			}
			owner, err := a.users.Owner(ctx)
			if err != nil {
				t.Fatal(err)
			}
			grants, err := identity.NewGrants(a.db, a.users, time.Hour, nil)
			if err != nil {
				t.Fatal(err)
			}
			a.catalog.SetTMDB(searchDown{})
			seedMixedSearch(t, a, ctx, shows)

			for _, surface := range []string{"jellyfin", "emby", "plex", "vela"} {
				instance, mounted := a.frontends.registry.Instance(core.Protocol(surface))
				if !mounted {
					instance, err = a.frontends.registry.Mount(ctx, core.Protocol(surface))
					if err != nil {
						t.Fatal(err)
					}
					t.Cleanup(func() { a.frontends.registry.Unmount(ctx, core.Protocol(surface)) })
				}
				handler := a.frontends.control.listeners.observe(core.Protocol(surface), "", instance.Handler())
				device := core.Device{ID: "search-replay"}
				token, err := grants.Issue(ctx, owner.ID, nil, surface, device)
				if err != nil {
					t.Fatal(err)
				}
				run := func(name, method, path, body string) (*httptest.ResponseRecorder, *store.QueryStats) {
					t.Helper()
					reqCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
					defer cancel()
					reqCtx, stats := store.WithQueryStats(reqCtx)
					r := httptest.NewRequest(method, path, strings.NewReader(body)).WithContext(reqCtx)
					r.RemoteAddr = "192.0.2.20:1234"
					r.Header.Set("Accept", "application/json")
					r.Header.Set("Content-Type", "application/json")
					switch surface {
					case "plex":
						r.Header.Set("X-Plex-Token", "test-owner")
					case "vela":
						r.Header.Set("Authorization", "Bearer "+token)
						r.Header.Set("X-Vela-Device-Id", device.ID)
					default:
						r.Header.Set("Authorization", `MediaBrowser Client="Plezy", DeviceId="`+device.ID+`", Token="`+token+`"`)
					}
					w := httptest.NewRecorder()
					start := time.Now()
					handler.ServeHTTP(w, r)
					t.Logf("%s/%s titles=%d status=%d queries=%d rows=%d time=%v db=%v", surface, name, shows*11, w.Code, stats.Queries(), stats.Rows(), time.Since(start), stats.DBTime())
					if w.Code != http.StatusOK {
						t.Errorf("%s %s returned %d: %s", method, path, w.Code, w.Body)
					}
					return w, stats
				}
				if surface == "jellyfin" || surface == "emby" {
					w, stats := run("plezy", requests[0].Method, plezyPath, "")
					var result struct {
						Items []struct{ Name, Type string }
					}
					if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
						t.Fatal(err)
					}
					if len(result.Items) != 100 || result.Items[0].Name != "Loudermilk" || result.Items[0].Type != "Series" || result.Items[1].Type != "Episode" {
						t.Fatalf("expected Loudermilk followed by episodes, got %d items", len(result.Items))
					}
					// Bound statements and returned DB rows independently of
					// library size. The ceiling allows 100 distinct parent
					// shows on a rendered page as well as the candidate facts.
					if stats.Queries() > 180 || stats.Rows() > 4000 {
						t.Errorf("mixed search exceeded DB budget: %d statements, %d rows", stats.Queries(), stats.Rows())
					}
					if shows > 400 {
						run("plezy-broad", http.MethodGet, strings.Replace(plezyPath, "loudermilk", "Fixture+Episode", 1), "")
					}
				}
				if shows < 1200 {
					continue
				}
				switch surface {
				case "jellyfin":
					paths := mixedSearchJellyfinRequests(protocol)
					for _, name := range slices.Sorted(maps.Keys(paths)) {
						run(name, http.MethodGet, paths[name], "")
					}
				case "emby":
					run("items", http.MethodGet, "/Items?SearchTerm=loudermilk&IncludeItemTypes=Movie,Series&Limit=24&Recursive=true", "")
					run("hints", http.MethodGet, "/Search/Hints?SearchTerm=loudermilk&Limit=24&IncludePeople=true", "")
				case "plex":
					for _, path := range []string{"/hubs/search", "/search", "/library/search"} {
						run(path, http.MethodGet, path+"?query=loudermilk&limit=30", "")
					}
				case "vela":
					for _, mode := range []string{"title", "typeahead", "auto"} {
						run(mode, http.MethodPost, "/vela/v0/search", fmt.Sprintf(`{"query":"loudermilk","mode":%q,"limit":24}`, mode))
					}
				}
			}
		})
	}
}

func seedMixedSearch(t *testing.T, a *App, ctx context.Context, shows int) {
	t.Helper()
	insert := func(title core.Title, browse bool) {
		if err := a.catalog.UpsertTitle(ctx, title, browse); err != nil {
			t.Fatal(err)
		}
	}
	released := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	for n := int64(1); n <= int64(shows); n++ {
		key := core.ShowKey(n)
		name := fmt.Sprintf("Fixture Series %d", n)
		if n == 1 {
			name = "Loudermilk"
		}
		insert(core.Title{Key: key, Type: core.TypeShow, Title: name, Released: released, IDs: core.IDs{TMDB: n}}, true)
		insert(core.Title{Key: core.SeasonKey(n, 1), Type: core.TypeSeason, ShowKey: key, Season: 1, Title: "Season 1", Released: released}, false)
		for e := 1; e <= 9; e++ {
			title := fmt.Sprintf("Fixture Episode %d", e)
			if e == 1 && n <= 400 {
				title = "Remember Loudermilk"
			}
			insert(core.Title{Key: core.EpisodeKey(n, 1, e), Type: core.TypeEpisode, ShowKey: key, Season: 1, Episode: e, Title: title, ShowTitle: name, Released: released, Popularity: float64(401 - n)}, false)
		}
	}
	if err := a.catalog.PrepareSearch(ctx); err != nil {
		t.Fatal(err)
	}
}

func mixedSearchJellyfinRequests(protocol *mbconform.Protocol) map[string]string {
	const term = "SearchTerm=loudermilk"
	const fields = "&Fields=PrimaryImageAspectRatio,CanDelete,MediaSourceCount&EnableTotalRecordCount=false&ImageTypeLimit=1"
	items := "/Items?" + term + "&Recursive=true"
	view, _ := ids.GUID(ids.View, int64(core.LibraryShows))
	requests := map[string]string{
		"web-tv-library":  items + "&ParentId=" + view + "&IncludeItemTypes=Series,Episode&Limit=100&IsMissing=false" + fields,
		"web-programs":    items + "&IncludeItemTypes=LiveTvProgram&Limit=100" + fields,
		"findroid":        items + "&IncludeItemTypes=Movie,Series",
		"web-all":         items + "&IncludeItemTypes=Movie,Series,Episode,Playlist,MusicAlbum,Audio,TvChannel,PhotoAlbum,Photo,AudioBook,Book,BoxSet&Limit=100&IsMissing=false" + fields,
		"web-video":       items + "&MediaTypes=Video&ExcludeItemTypes=Movie,Episode,TvChannel&Limit=100" + fields,
		"web-people":      "/Persons?" + term + "&ExcludePersonTypes=Artist,AlbumArtist&Limit=100" + fields,
		"web-artists":     "/Persons?" + term + "&PersonTypes=Artist,AlbumArtist&Limit=100" + fields,
		"web-studios":     "/Studios?" + term + "&Limit=100" + fields,
		"swiftfin-people": "/Persons?" + term + "&Limit=20",
	}
	for _, kind := range []string{"Movie", "Series", "BoxSet,UserView", "Episode", "MusicVideo", "Video", "LiveTvProgram", "TvChannel", "MusicArtist"} {
		requests["swiftfin-"+kind] = items + "&IncludeItemTypes=" + kind + "&SortBy=Name&SortOrder=Ascending&Limit=20"
	}
	for _, captured := range protocol.Corpus("infuse-jellyfin") {
		if strings.Contains(captured.Path, "searchTerm=Sintel") {
			path, _, _ := strings.Cut(captured.Path, "&userId=")
			requests["infuse-"+strings.TrimPrefix(strings.SplitN(path, "?", 2)[0], "/")] = strings.Replace(path, "Sintel", "loudermilk", 1)
		}
	}
	return requests
}

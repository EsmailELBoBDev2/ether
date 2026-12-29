package adapters_test

import (
	"encoding/json"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	_ "github.com/braedonsaunders/ether/internal/favorites"
	"github.com/braedonsaunders/ether/internal/frontend"
	"github.com/braedonsaunders/ether/internal/pluginitems"
	"github.com/braedonsaunders/ether/internal/plugins"
	_ "github.com/braedonsaunders/ether/internal/watchlist"
)

const keptID = "community.example.demo"

func demoLibrary(t *testing.T) (*kindTestHarness, core.Library, func(string)) {
	h := newKindTestHarness(t, time.Second, nil)
	h.rt.routes["/ether/configure"] = func(plugins.Request) (plugins.Response, error) { return plugins.Response{Status: 200}, nil }
	installStudioManifest(t, h.mgr, map[string]any{"id": keptID, "version": "1.0.0", "name": "Demo", "ether": map[string]any{
		"protocol": 1, "kind": "content", "summary": "Demo music", "runtime": map[string]any{"kind": "hosted", "entry": "dist/plugin.js"},
		"capabilities": []string{"catalog_provider", "kind_resolver"},
		"settings":     map[string]any{"type": "object", "properties": map[string]any{"size": map[string]any{"type": "string", "default": "standard"}}},
		"contributes": map[string]any{"mediaKinds": []any{map[string]any{"key": "music", "label": "Music", "media": "music",
			"fields":  []map[string]any{{"key": "genre", "type": "string", "label": "Genre", "indexed": true}},
			"browse":  map[string]any{"sorts": []string{"added", "title"}, "facets": []string{"genre"}},
			"present": map[string]any{"vela": map[string]any{"type": "shows"}, "mediaBrowser": map[string]any{"collectionType": "music"}},
			"library": map[string]any{"name": "Music", "shelves": []map[string]any{{"key": "demo", "label": "Demo albums", "level": "album", "sort": "added", "direction": "desc"}}, "keptOnly": map[string]string{"setting": "size", "value": "own"}},
			"levels":  []any{map[string]any{"key": "artist", "label": "Artist", "container": true}, map[string]any{"key": "album", "parent": "artist", "label": "Album", "container": true}, map[string]any{"key": "track", "parent": "album", "label": "Track", "playable": true}},
			"sync":    map[string]any{"mode": "pull", "intervalSeconds": 3600},
		}}}}}, nil)
	return h, pluginLibraryOf(t, h, keptID), func(size string) {
		t.Helper()
		if _, err := h.mgr.Configure(t.Context(), keptID, map[string]any{"size": size}); err != nil {
			t.Fatal(err)
		}
	}
}
func TestKeptLibrary(t *testing.T) {
	h, lib, set := demoLibrary(t)
	ctx := t.Context()
	_, err := h.items.KindUpsert(ctx, keptID, "music", []core.KindItem{{ID: "a", Level: "artist", Title: "Demo Artist"}, {ID: "b", Level: "album", Title: "Demo Album", ParentID: "a"}, {ID: "c", Level: "track", Title: "Demo Song", ParentID: "b", Playable: true}})
	if err != nil {
		t.Fatal(err)
	}
	var album core.RatingKey
	if err = h.db.QueryRow("SELECT seq+? FROM plugin_items WHERE external_id='b'", core.PluginKeyOffset).Scan(&album); err != nil {
		t.Fatal(err)
	}
	count := func(want int) {
		t.Helper()
		for _, id := range []int64{1, 2} {
			n, err := h.catalog.Count(core.WithCatalogViewer(ctx, &core.User{ID: id}), lib)
			if err != nil || n != want {
				t.Fatalf("viewer %d got %d want %d: %v", id, n, want, err)
			}
		}
	}
	count(1)
	set("own")
	if _, err = h.items.SyncKind(ctx, keptID, "music", pluginitems.SyncOptions{FullWalk: true, Force: true}); err != nil {
		t.Fatal(err)
	}
	count(0)
	for range 2 {
		p, err := h.items.DiscoveryPolicy(ctx, lib)
		if err != nil {
			t.Fatal(err)
		}
		got, err := h.items.Search(ctx, pluginitems.SearchQuery{LibraryID: lib.ID, Policy: p.ForSearch(), Query: "Demo Artist", Limit: 5})
		if err != nil || len(got.Items) != 1 {
			t.Fatalf("search %d: %v", len(got.Items), err)
		}
	}
	set("standard")
	count(1)
	set("own")
	count(0)
	tx, err := h.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err = tx.Exec("INSERT INTO favorites_items(viewer_id,kind,subject_id,added_at) VALUES(1,'title',?,1)", fmt.Sprint(int64(album))); err != nil {
		t.Fatal(err)
	}
	synced := make(chan error, 1)
	go func() {
		_, err := h.items.SyncKind(ctx, keptID, "music", pluginitems.SyncOptions{FullWalk: true})
		synced <- err
	}()
	// The SQLite test database has one connection. Release it before waiting.
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err = <-synced; err != nil {
		t.Fatal(err)
	}
	count(1)
	kids, err := h.catalog.Children(ctx, album, false, "", 10)
	if err != nil || len(kids.Items) != 1 {
		t.Fatalf("children %d %v", len(kids.Items), err)
	}
	page, ok, err := h.catalog.MusicParentItems(ctx, lib, []frontend.MusicParentGroup{{Keys: []core.RatingKey{album}}}, frontend.ItemQuery{Level: "track", Limit: 10})
	if !ok || err != nil || len(page.Items) != 1 {
		t.Fatalf("AlbumIds %d %v %v", len(page.Items), ok, err)
	}
}
func TestKeptProjection(t *testing.T) {
	if os.Getenv("ETHER_KEPT_SCALE") != "1" {
		t.Skip("set ETHER_KEPT_SCALE=1 to populate 250,000 demo rows")
	}
	h, lib, set := demoLibrary(t)
	ctx := t.Context()
	exec := func(s string, args ...any) {
		t.Helper()
		if _, err := h.db.ExecContext(ctx, s, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO plugin_items(item_ref,seq,plugin_id,kind_key,library_id,external_id,parent_ref,level,title,sort_title,added_at,updated_at,seen_at)
 WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<250000)
 SELECT 'pk:community.example.demo:music:'||i,i,'community.example.demo','music',?,''||i,
 CASE WHEN i<=150 OR i>10150 THEN '' WHEN i>5650 OR i<=650 THEN 'pk:community.example.demo:music:'||(1+i%150) ELSE 'pk:community.example.demo:music:'||(151+(i-651)/10) END,
 CASE WHEN i<=150 OR i>10150 THEN 'artist' WHEN i>5650 OR i<=650 THEN 'album' ELSE 'track' END,'Demo '||i,'demo '||i,1,1,1 FROM n`, lib.ID)
	exec("INSERT INTO state_watch(user_id,rating_key,view_count) SELECT 1+seq%2,seq+?,1 FROM plugin_items WHERE level='track'", core.PluginKeyOffset)
	exec("ANALYZE plugin_items")
	for _, mode := range []string{"standard", "own"} {
		set(mode)
		for _, noTotal := range []bool{true, false} {
			for range 3 {
				start := time.Now()
				page, err := h.catalog.Browse(ctx, lib, frontend.ItemQuery{Level: "artist", NoTotal: noTotal}, "", 50)
				t.Logf("%s noTotal=%t projected=%d total=%d elapsed=%v", mode, noTotal, len(page.Items), page.Total, time.Since(start))
				if err != nil || len(page.Items) != 50 || mode == "own" && !noTotal && page.Total != 150 {
					t.Fatalf("browse: %v", err)
				}
			}
		}
	}
	exec("DELETE FROM state_watch")
	exec("INSERT INTO state_watch(user_id,rating_key,view_count) SELECT 1+seq%2,seq+?,1 FROM plugin_items WHERE level='album'", core.PluginKeyOffset)
	exec("INSERT INTO plugin_item_fields(item_ref,field,v_text) SELECT item_ref,'genre','Style '||(seq%20) FROM plugin_items WHERE level='album'")
	for range 3 {
		start := time.Now()
		page, err := h.catalog.Browse(ctx, lib, frontend.ItemQuery{Level: "album", Recursive: true}, "", 50)
		t.Logf("5000 albums projected=%d total=%d elapsed=%v", len(page.Items), page.Total, time.Since(start))
		if err != nil || len(page.Items) != 50 || page.Total != 5000 {
			t.Fatal(err)
		}
		start = time.Now()
		genres, err := h.catalog.FacetsAtLevel(ctx, lib, "album", "genre")
		t.Logf("5000 albums grouped=%d elapsed=%v", len(genres), time.Since(start))
		if err != nil || len(genres) != 20 || genres[0].Count != 250 {
			t.Fatalf("%v %v", genres, err)
		}
	}

}

func TestKeptGenres(t *testing.T) {
	h, lib, set := demoLibrary(t)
	ctx := t.Context()
	for _, genre := range []string{"Night", "Day"} {
		b, _ := json.Marshal(genre)
		if _, err := h.items.KindUpsert(ctx, keptID, "music", []core.KindItem{{ID: genre, Level: "artist", Title: genre, Fields: map[string]json.RawMessage{"genre": b}}}); err != nil {
			t.Fatal(err)
		}
	}
	check := func(n int) {
		t.Helper()
		genres, err := h.catalog.Facets(ctx, lib, "genre")
		if err != nil || len(genres) != n || n == 1 && (genres[0].Title != "Night" || genres[0].Count != 1) {
			t.Fatalf("genres %v want %d: %v", genres, n, err)
		}
	}
	set("own")
	check(0)
	if _, err := h.db.Exec("INSERT INTO state_watch(user_id,rating_key,user_rating) SELECT 2,seq+?,8 FROM plugin_items WHERE external_id='Night'", core.PluginKeyOffset); err != nil {
		t.Fatal(err)
	}
	check(1)
	set("standard")
	check(2)
}

func TestKeptListingMatrix(t *testing.T) {
	h, lib, set := demoLibrary(t)
	ctx := t.Context()
	h.users[2] = &core.User{ID: 2, Username: "guest", AllowedLibraries: []core.LibraryID{lib.ID}}
	for _, name := range []string{"Day", "Night"} {
		b, _ := json.Marshal(name)
		if _, err := h.items.KindUpsert(ctx, keptID, "music", []core.KindItem{
			{ID: "act" + name, Level: "artist", Title: name},
			{ID: name, ParentID: "act" + name, Level: "album", Title: name, Fields: map[string]json.RawMessage{"genre": b}},
		}); err != nil {
			t.Fatal(err)
		}
	}
	var artists []core.RatingKey
	for _, name := range []string{"actNight", "actDay"} {
		var k core.RatingKey
		if err := h.db.QueryRow("SELECT seq+? FROM plugin_items WHERE external_id=?", core.PluginKeyOffset, name).Scan(&k); err != nil {
			t.Fatal(err)
		}
		artists = append(artists, k)
	}
	view := fmt.Sprint(int64(lib.ID))
	exp := h.experienceFor(t, "vela")
	mb := h.experienceFor(t, "jellyfin")
	for _, step := range []struct {
		mode string
		save int
		want int
	}{{"standard", 0, 2}, {"own", 0, 0}, {"own", 1, 1}, {"standard", 0, 2}, {"own", 0, 1}, {"own", -1, 0}} {
		set(step.mode)
		if step.save == 1 {
			if _, err := h.db.Exec("INSERT INTO favorites_items(viewer_id,kind,subject_id,added_at) SELECT 1,'title',CAST(seq+? AS TEXT),1 FROM plugin_items WHERE external_id='Day'", core.PluginKeyOffset); err != nil {
				t.Fatal(err)
			}
		} else if step.save < 0 {
			if _, err := h.db.Exec("DELETE FROM favorites_items WHERE viewer_id=1"); err != nil {
				t.Fatal(err)
			}
		}
		t.Run(fmt.Sprintf("%s-%d", step.mode, step.want), func(t *testing.T) {
			check := func(test string, n int, err error) {
				t.Helper()
				if err != nil || n != step.want {
					t.Errorf("%s got %d want %d: %v", test, n, step.want, err)
				}
			}
			q := pluginitems.BrowseQuery{LibraryID: lib.ID, Level: "album", Limit: 10}
			page, err := h.items.Browse(ctx, q)
			check("albums", len(page.Items), err)
			check("total", page.Total, err)
			if step.want == 1 && len(page.Items) > 0 && page.Items[0].ID != "Day" {
				t.Error("wrong album")
			}
			n, err := h.catalog.Count(ctx, lib)
			check("root count", n, err)
			tally, err := h.items.LibraryTally(ctx, lib.ID)
			check("album tally", tally["album"], err)
			levels, _, err := h.items.ConsoleTallies(ctx, []core.Library{lib})
			check("console", levels[lib.ID]["album"], err)
			for _, label := range []string{"Night", "Day"} {
				found, err := h.items.HasFacetValue(ctx, lib.ID, "album", "genre", label)
				if err != nil || found != (step.want == 2 || step.want == 1 && label == "Day") {
					t.Errorf("named genre %s %v %v", label, found, err)
				}
			}
			blank, _, err := h.catalog.MusicParentItems(ctx, lib, nil, frontend.ItemQuery{Level: "album", Limit: 10, Filter: core.Filter{Query: "  "}})
			check("blank query", len(blank.Items), err)
			filtered, _, err := h.catalog.MusicParentItems(ctx, lib, []frontend.MusicParentGroup{{Keys: artists, PersonIDs: []int64{7}}}, frontend.ItemQuery{Level: "album", Limit: 10})
			check("artist filter", len(filtered.Items), err)
			check("artist total", filtered.Total, err)
			search, _, err := h.catalog.MusicParentItems(ctx, lib, nil, frontend.ItemQuery{Level: "album", Limit: 10, Filter: core.Filter{Query: "Night"}})
			if err != nil || len(search.Items) != 1 {
				t.Errorf("real search %d %v", len(search.Items), err)
			}
			cols, err := h.items.FacetCollections(ctx, pluginitems.FacetCollectionsQuery{LibraryID: lib.ID, Level: "album", FieldKey: "genre"})
			check("collections", len(cols.Items), err)
			genres, n, err := mb.FacetPageAtLevel(ctx, h.users[2], core.Device{}, view, "album", "genre", 0, 20)
			check("MediaBrowser genres", len(genres), err)
			check("MediaBrowser genre count", n, err)
			for _, g := range genres {
				q.Facets = map[string][]string{"genre": {g.Title}}
				page, err := h.items.Browse(ctx, q)
				if err != nil || len(page.Items) != 1 || g.Count != 1 || g.Title != page.Items[0].Title {
					t.Errorf("genre %+v: %v", g, err)
				}
			}
			for _, u := range h.users {
				home, err := exp.PluginLibraryRows(ctx, u, core.Device{}, view, "recommended")
				count := 0
				for _, row := range home.Rows {
					if len(row.Items) == 0 {
						t.Errorf("empty Home row %s", row.ID)
					}
					if row.ID == "plugin:"+view+":shelf:demo" {
						count = len(row.Items)
					}
				}
				check("Home "+u.Username, count, err)
			}
		})
	}
}

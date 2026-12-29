package adapters_test

import (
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
			"library": map[string]any{"name": "Music", "keptOnly": map[string]string{"setting": "size", "value": "own"}},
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
 CASE WHEN i<=150 OR i>5650 THEN '' WHEN i<=650 THEN 'pk:community.example.demo:music:'||(1+i%150) ELSE 'pk:community.example.demo:music:'||(151+(i-651)/10) END,
 CASE WHEN i<=150 OR i>5650 THEN 'artist' WHEN i<=650 THEN 'album' ELSE 'track' END,'Demo '||i,'demo '||i,1,1,1 FROM n`, lib.ID)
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
}

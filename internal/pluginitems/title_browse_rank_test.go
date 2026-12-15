package pluginitems

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/catalog"
	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/plugins"
	"github.com/braedonsaunders/ether/internal/store"
)

func TestTitleBrowseRankPagesAcrossStores(t *testing.T) {
	ctx := context.Background()
	pluginsStore, db := openTestService(t, Options{DisableWriteChunkBudget: true})
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	c, err := catalog.New(db, nil, config.Catalog{}, nil, catalog.WithNow(func() time.Time { return now }))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)

	const pluginID = "community.titleunion"
	const libraryID core.LibraryID = 43
	decl := plugins.MediaKindMeta{
		Key: "film", Label: "Films",
		Library: plugins.KindLibraryDecl{Name: "Films"},
		Levels:  []plugins.KindLevel{{Key: "film", Label: "Film", Playable: true}},
		Fields:  []plugins.KindField{{Key: "popularity", Type: "float", Label: "Popularity"}},
		Sync:    plugins.KindSyncDecl{Mode: plugins.KindSyncPull},
	}
	if _, err := pluginsStore.UpsertKind(ctx, pluginID, libraryID, decl, false); err != nil {
		t.Fatal(err)
	}
	insert := func(first, end int) {
		t.Helper()
		items := make([]core.KindItem, 0, end-first)
		for i := first; i < end; i++ {
			items = append(items, core.KindItem{ID: fmt.Sprint(i), Level: "film", Playable: true,
				Title: fmt.Sprintf("Film %05d", i), Fields: map[string]json.RawMessage{"popularity": json.RawMessage(fmt.Sprint(i + 10))},
			})
		}
		for batch := range slices.Chunk(items, 100) {
			if n, err := pluginsStore.UpsertItems(ctx, pluginID, decl.Key, batch); err != nil || n != len(batch) {
				t.Fatalf("upserted %d of %d items: %v", n, len(batch), err)
			}
		}
	}
	insert(0, 5)
	native := core.MovieKey(1)
	if err := c.UpsertTitle(ctx, core.Title{Key: native, Type: core.TypeMovie, Title: "First Film", Popularity: 10_000,
		Released: now.AddDate(-1, 0, 0)}, true); err != nil {
		t.Fatal(err)
	}
	pluginKey := func(i int) core.RatingKey {
		t.Helper()
		ref := core.NewItemRef(pluginID, decl.Key, fmt.Sprint(i))
		items, err := pluginsStore.GetByRefs(ctx, []core.ItemRef{ref})
		if err != nil || items[ref].Item.Key == 0 {
			t.Fatalf("read plugin fixture item %d: %v", i, err)
		}
		return items[ref].Item.Key
	}
	watched := pluginKey(0)
	if _, err := db.ExecContext(ctx, "INSERT INTO state_watch(user_id,rating_key,view_count) VALUES(?,?,1)", 7, watched); err != nil {
		t.Fatal(err)
	}
	unplayed := false
	read := func(offset, total int, overlap bool, want ...core.RatingKey) int64 {
		t.Helper()
		req, stats := store.WithQueryStats(ctx)
		rank, err := pluginsStore.TitleBrowseRank(req, BrowseQuery{
			LibraryID: libraryID, Level: decl.Key, ViewerID: 7, Watched: &unplayed,
		}, core.SortPopularity, nil, false)
		if err != nil {
			t.Fatal(err)
		}
		ranks := []core.TitleBrowseRank{rank}
		if overlap {
			ranks = append(ranks, rank)
		}
		page, err := c.BrowseTitleUnion(req, core.BrowseQuery{Sort: core.SortPopularity, Desc: true, Offset: offset, Limit: len(want)},
			[]core.Filter{{Type: core.TypeMovie}}, ranks...)
		if err != nil {
			t.Fatal(err)
		}
		var got []core.RatingKey
		for _, item := range page.Items {
			got = append(got, item.Key)
		}
		if !page.TotalExact || page.Total != total || !slices.Equal(got, want) {
			t.Fatalf("offset %d: keys=%v total=%d exact=%t, want %v and exact total %d", offset, got, page.Total, page.TotalExact, want, total)
		}
		if n := stats.Queries(); n > 12 {
			t.Fatalf("offset %d: %d SQL queries, ceiling 12", offset, n)
		}
		if n := stats.MaxRows(); n > 2 {
			t.Fatalf("offset %d: read %d rows in a statement for a two-title page", offset, n)
		}
		return stats.Queries()
	}
	c.ClearTitleSnapshots()
	small := read(0, 5, false, native, pluginKey(4))
	insert(5, 1600)
	c.ClearTitleSnapshots()
	if large := read(0, 1600, false, native, pluginKey(1599)); large > small {
		t.Fatalf("growing the plugin store increased SQL queries from %d to %d", small, large)
	}
	read(1598, 1600, false, pluginKey(2), pluginKey(1))
	read(1598, 1600, true, pluginKey(2), pluginKey(1))
}

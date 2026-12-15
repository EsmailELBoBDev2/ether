package catalog

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
)

func TestTitleUnionRetriesIncompleteThirdWindow(t *testing.T) {
	ctx := core.WithCatalogViewer(context.Background(), &core.User{ID: 12})
	db := store.OpenTest(t)
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	c, err := New(db, nil, config.Catalog{}, nil, WithNow(func() time.Time { return now }))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	for _, ddl := range []string{
		"CREATE TABLE IF NOT EXISTS state_watch_listing(user_id BIGINT PRIMARY KEY, committed BIGINT NOT NULL)",
		"CREATE TABLE IF NOT EXISTS watchlist_items_revision(user_id BIGINT PRIMARY KEY, generation BIGINT NOT NULL)",
		"CREATE TABLE union_window_fixture(id BIGINT PRIMARY KEY)",
	} {
		if _, err := db.ExecContext(ctx, ddl); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.ExecContext(ctx, `WITH RECURSIVE seq(n) AS (SELECT 1 UNION ALL SELECT n+1 FROM seq WHERE n<8600)
		INSERT INTO union_window_fixture(id) SELECT n FROM seq`); err != nil {
		t.Fatal(err)
	}

	// Use narrow synthetic plugin keys so the fixture tests ordering and
	// cache recovery without seeding 8,600 full catalogue title records.
	projection := core.TitleBrowseRank{
		SQL:           fmt.Sprintf("SELECT %d+id AS rating_key, id AS sort_value, '' AS sort_title FROM union_window_fixture", core.PluginKeyOffset),
		MembershipSQL: fmt.Sprintf("SELECT %d+id AS rating_key FROM union_window_fixture", core.PluginKeyOffset),
	}
	plan := newTitleUnionPlan(projection, nil)
	stamp, ok := c.titleUnionRevision(ctx, plan)
	if !ok {
		t.Fatal("missing title union cache revision")
	}
	filters := []string{"date-created-window-fixture"}
	q := core.BrowseQuery{Sort: core.SortAdded, Desc: true, Offset: 8500, Limit: 50}
	scope, ok := titleUnionScope(filters, nil)
	if !ok {
		t.Fatal("missing title union cache scope")
	}
	countKey := titleUnionCountKey{stamp: stamp, scope: scope}
	windowKey := titleUnionWindowKey{count: countKey, sort: q.Sort, desc: q.Desc, start: 8192}

	check := func(q core.BrowseQuery, total, size int) {
		t.Helper()
		page, err := c.cachedTitleUnionPage(ctx, q, plan, filters, nil, stamp)
		if err != nil || !page.TotalExact || page.Total != total || len(page.Items) != size {
			t.Fatalf("offset %d: page size %d total %d exact %t, err %v", q.Offset, len(page.Items), page.Total, page.TotalExact, err)
		}
		if size > 0 && page.Items[0].Key != core.PluginKey(int64(total-q.Offset)) {
			t.Fatalf("offset %d: first key %d", q.Offset, page.Items[0].Key)
		}
	}
	check(q, 8600, 50)
	pageKey := fmt.Sprintf("title-union:%+v:%d:%d", windowKey, q.Offset, q.Limit)
	c.cacheMu.Lock()
	c.browseCache.Add(pageKey, cachedBrowse{page: core.Page{Total: 8600, TotalExact: true}})
	c.cacheMu.Unlock()
	check(q, 8600, 50)

	// Simulate an older count that outlived a short rank read. A direct
	// recount distinguishes a real end-of-list from an incomplete window.
	c.cacheMu.Lock()
	c.titleUnionCounts.Add(countKey, 9000)
	c.cacheMu.Unlock()
	q.Offset = 8700
	check(q, 8600, 0)
}

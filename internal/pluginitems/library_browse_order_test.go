package pluginitems

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/store"
)

func TestMediaBrowserPluginOrderSQLitePlans(t *testing.T) {
	ctx := context.Background()
	s, db := openTestService(t, Options{})
	if store.DialectOf(db) != store.SQLite {
		t.Skip("SQLite query-plan assertions")
	}
	for _, sort := range []string{"added:desc", "added:asc", "title:desc", "title:asc", "released:desc", "released:asc"} {
		t.Run(sort, func(t *testing.T) {
			q := BrowseQuery{LibraryID: 91, Level: "work", Sort: sort, Limit: 25, OrderedLibrary: true, MaxContentRating: "PG"}
			col, kind, desc, defaultDesc := parseBrowseSort(q)
			plan, err := s.buildBrowsePlan(ctx, q, "", q.Level, col, kind, desc, defaultDesc, q.Limit, browseTallyInfo{})
			if err != nil {
				t.Fatal(err)
			}
			idx := libraryBrowseIndex(col, desc, true)
			for _, cursor := range []browseCursor{{}, {ItemRef: "test/works/work", IntVal: 100, StrVal: "work"}} {
				spans := libraryBrowseRanges(plan, col, kind, cursor, desc)
				if col == "released" {
					spans = releaseBrowseRanges(plan, cursor, desc)
				}
				for _, span := range spans {
					query, args := plan.pageSQLAndArgs(false, "i.item_ref", span.where, span.args, browseOrderBy(col, desc), q.Limit+1)
					explain := explainSQLitePlan(t, ctx, db, query, args...)
					t.Log(explain)
					if !strings.Contains(explain, "SEARCH i USING INDEX "+idx+" (library_id=? AND level=?") ||
						strings.Contains(explain, "TEMP B-TREE") {
						t.Fatalf("expected an ordered index seek through %s: %s", idx, explain)
					}
				}
			}
		})
	}
}

func TestMediaBrowserPluginOrderPostgresPlans(t *testing.T) {
	ctx := context.Background()
	s, db := openTestService(t, Options{})
	if store.DialectOf(db) != store.Postgres {
		t.Skip("PostgreSQL query-plan assertions")
	}
	readCtx, done, err := s.beginCatalogueRead(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer done()
	for _, levels := range [][]string{nil, {"clip", "extra"}} {
		for _, sort := range []string{"added:desc", "title:asc", "released:desc"} {
			q := BrowseQuery{
				LibraryID: 91, Levels: levels, AnyLevel: len(levels) == 0,
				Sort: sort, Limit: 25, OrderedLibrary: true, MaxContentRating: "PG",
			}
			col, kind, desc, defaultDesc := parseBrowseSort(q)
			plan, err := s.buildBrowsePlan(readCtx, q, "", "", col, kind, desc, defaultDesc, q.Limit, browseTallyInfo{})
			if err != nil {
				t.Fatal(err)
			}
			restore, err := s.preferLibraryOrder(readCtx, plan)
			if err != nil {
				t.Fatal(err)
			}
			query, args := plan.pageSQLAndArgs(true, prefixedItemCols("i."), plan.baseWhere, plan.baseArgs, browseOrderBy(col, desc), q.Limit+1)
			rows, err := s.catalogueReader(readCtx).QueryContext(readCtx, "EXPLAIN (COSTS OFF) "+query, args...)
			if err != nil {
				t.Fatal(err)
			}
			var lines []string
			for rows.Next() {
				var line string
				if err := rows.Scan(&line); err != nil {
					rows.Close()
					t.Fatal(err)
				}
				lines = append(lines, line)
			}
			if err := rows.Err(); err != nil {
				rows.Close()
				t.Fatal(err)
			}
			rows.Close()
			if err := restore(); err != nil {
				t.Fatal(err)
			}
			planText := strings.Join(lines, "\n")
			t.Logf("%s %v\n%s", sort, levels, planText)
			if !strings.Contains(planText, "Index Scan") || strings.Contains(planText, "Sort") {
				t.Fatalf("expected ordered PostgreSQL index access, got %s", planText)
			}
		}
	}
}

func TestPluginLibraryReleaseBoundaryFollowsStoredDates(t *testing.T) {
	ctx := context.Background()
	s, db := openTestService(t, Options{})
	if _, err := db.ExecContext(ctx, `
INSERT INTO plugin_items (item_ref, seq, plugin_id, kind_key, library_id, external_id, level,
	title, sort_title, released, added_at, updated_at, seen_at)
VALUES ('pk:test:clip:a', 1, 'test', 'clip', 91, 'a', 'clip', 'A', 'a', 100, 0, 0, 0),
	('pk:test:clip:b', 2, 'test', 'clip', 91, 'b', 'clip', 'B', 'b', 300, 0, 0, 0),
	('pk:test:clip:c', 3, 'test', 'clip', 92, 'c', 'clip', 'C', 'c', 201, 0, 0, 0)`); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		oldest, upcoming time.Time
		home, cinema     int64
	}{
		{time.Unix(99, 0), time.Unix(201, 0), 100, 300},
		{time.Unix(100, 0), time.Unix(299, 0), 100, 300},
		{time.Unix(100, 1), time.Unix(300, 0), 300, 0},
		{time.Unix(301, 0), time.Time{}, 0, 0},
	} {
		home, cinema, err := s.PluginBrowseReleaseBoundary(ctx, 91, tc.oldest, tc.upcoming)
		if err != nil || home != tc.home || cinema != tc.cinema {
			t.Fatalf("release boundaries = %d, %d, %v, want %d, %d", home, cinema, err, tc.home, tc.cinema)
		}
	}
	countKey := func(oldest, upcoming time.Time, want int) string {
		t.Helper()
		readCtx, done, err := s.beginCatalogueRead(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer done()
		q := BrowseQuery{
			LibraryID: 91, Level: "clip", Sort: "added:desc", Limit: 25, OrderedLibrary: true,
			ProjectedReleaseOldest: oldest, ProjectedReleaseUpcoming: upcoming,
		}
		col, kind, desc, defaultDesc := parseBrowseSort(q)
		plan, err := s.buildBrowsePlan(readCtx, q, "", q.Level, col, kind, desc, defaultDesc, q.Limit, browseTallyInfo{})
		if err != nil {
			t.Fatal(err)
		}
		query, args := plan.countSQLAndArgs(store.DialectOf(db) == store.Postgres)
		var count int
		err = s.catalogueReader(readCtx).QueryRowContext(readCtx, query, args...).Scan(&count)
		if err != nil || count != want {
			t.Fatalf("count = %d, %v, want %d", count, err, want)
		}
		return browseCountCacheKey("browse", query, args)
	}
	before := countKey(time.Unix(99, 0), time.Unix(201, 0), 1)
	if key := countKey(time.Unix(100, 0), time.Unix(299, 0), 1); key != before {
		t.Fatal("count cache key changed between the same stored boundaries")
	}
	afterHome := countKey(time.Unix(100, 1), time.Unix(299, 0), 2)
	if afterHome == before {
		t.Fatal("count cache key did not change at the cinema-age boundary")
	}
	if key := countKey(time.Unix(100, 1), time.Unix(300, 0), 1); key == afterHome {
		t.Fatal("count cache key did not change at the upcoming boundary")
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, "UPDATE plugin_items SET released=400 WHERE library_id=91 AND seq=2"); err != nil {
		t.Fatal(err)
	}
	if err := s.commitCatalogueWrite(ctx, tx); err != nil {
		t.Fatal(err)
	}
	home, _, err := s.PluginBrowseReleaseBoundary(ctx, 91, time.Unix(301, 0), time.Time{})
	if err != nil || home != 400 {
		t.Fatalf("boundary after catalogue write = %d, %v, want 400", home, err)
	}

}

func TestPluginLibrarySortsShareExactCountStatement(t *testing.T) {
	ctx := context.Background()
	s, db := openTestService(t, Options{})
	var wantSQL string
	var wantArgs []any
	for _, sort := range []string{"title:asc", "added:desc", "released:desc"} {
		q := BrowseQuery{LibraryID: 91, Level: "clip", Sort: sort, Limit: 25, OrderedLibrary: true,
			ProjectedVisibility:     "NOT EXISTS (SELECT 1 FROM plugin_item_fields f WHERE f.item_ref=i.item_ref AND f.field=?)",
			ProjectedVisibilityArgs: []any{"genre"}}
		col, kind, desc, defaultDesc := parseBrowseSort(q)
		plan, err := s.buildBrowsePlan(ctx, q, "", q.Level, col, kind, desc, defaultDesc, q.Limit, browseTallyInfo{singleLevel: true})
		if err != nil {
			t.Fatal(err)
		}
		query, args := plan.countSQLAndArgs(store.DialectOf(db) == store.Postgres)
		if wantSQL == "" {
			wantSQL, wantArgs = query, args
		}
		if query != wantSQL || !reflect.DeepEqual(args, wantArgs) {
			t.Fatalf("%s count differs: %s %v, want %s %v", sort, query, args, wantSQL, wantArgs)
		}
	}
}

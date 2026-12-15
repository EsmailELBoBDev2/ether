package pluginitems

import (
	"context"
	"strings"
	"testing"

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

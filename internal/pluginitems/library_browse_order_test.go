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

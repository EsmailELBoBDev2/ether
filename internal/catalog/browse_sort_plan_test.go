package catalog

import (
	"strings"
	"testing"

	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
)

func TestSectionBrowseSortQueryPlan(t *testing.T) {
	db := store.OpenTest(t)
	if store.DialectOf(db) != store.SQLite {
		t.Skip("SQLite query plan")
	}
	c, err := New(db, nil, config.Catalog{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, alias, index string
		typ                core.MediaType
		terms              []core.BrowseSortTerm
	}{
		{"latest air date", "s", "catalog_season_added_desc", core.TypeSeason, []core.BrowseSortTerm{{Sort: core.SortAdded, Desc: true}}},
		{"premiere", "s", "catalog_season_premiere_asc", core.TypeSeason, []core.BrowseSortTerm{{Sort: core.SortReleased, MissingLast: true}}},
		{"title and episode number", "e", "catalog_episode_title_index", core.TypeEpisode, []core.BrowseSortTerm{{Sort: core.SortTitle}, {Sort: core.SortIndex}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, stats := store.WithQueryStats(t.Context())
			q := core.BrowseQuery{Filter: core.Filter{Type: tc.typ}, SortTerms: tc.terms}
			var predicate string
			var args []any
			var err error
			if tc.typ == core.TypeSeason {
				predicate, args, err = c.storedSeasonsWhere(q.Filter, false)
			} else {
				predicate, args, err = c.storedEpisodesWhere(q.Filter)
			}
			if err != nil {
				t.Fatal(err)
			}
			from := c.sortPageFrom(tc.alias, "")
			if _, err := c.browseSortTermPage(ctx, q, tc.alias, from, predicate, args, 50000, 0, 10); err != nil {
				t.Fatal(err)
			}
			for _, stmt := range stats.Statements() {
				if !strings.HasPrefix(stmt.SQL, "SELECT "+tc.alias+".key,") {
					continue
				}
				rows, err := db.QueryContext(t.Context(), "EXPLAIN QUERY PLAN "+stmt.SQL, append(args, 10, 0)...)
				if err != nil {
					t.Fatal(err)
				}
				defer rows.Close()
				var plan strings.Builder
				for rows.Next() {
					var id, parent, unused int
					var step string
					if err := rows.Scan(&id, &parent, &unused, &step); err != nil {
						t.Fatal(err)
					}
					plan.WriteString(step + "\n")
				}
				if err := rows.Err(); err != nil {
					t.Fatal(err)
				}
				if !strings.Contains(plan.String(), tc.index) || strings.Contains(plan.String(), "TEMP B-TREE") {
					t.Fatalf("expected ordered walk of %s:\n%s", tc.index, &plan)
				}
				return
			}
			t.Fatal("missing section browse page SQL")
		})
	}
}

package pluginitems

import (
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/libraryfilter"
	"github.com/braedonsaunders/ether/internal/store"
)

// The shelf admission guardrails for the pages that are not a plain library
// shelf.
//
//   - TestShelfAdmissionCollectionFacetReadBound: a facet shelf of a
//     collection view reads its members' posting run and stops after a page,
//     at one size and at ten times that size.
//
// The fixture is in shelf_guardrail_test.go.

const (
	shelfGuardCollection = int64(97)
	shelfGuardView       = core.LibraryID(72)
)

// collect makes films the members of the fixture's collection view, through
// the collection writer. The view picks each film that member keeps, and each
// of that film's reels as a member of its own. It returns the film of every
// member.
func (g *shelfGuard) collect(member func(n int) bool) []int {
	g.t.Helper()
	var films, reeled []int
	for n := range g.items {
		if member(n) {
			films = append(films, n)
			if shelfGuardFilmOf(n).reels > 0 {
				reeled = append(reeled, n)
			}
		}
	}
	keys := make(map[int]core.RatingKey, len(reeled))
	for i, key := range g.keys(reeled) {
		keys[reeled[i]] = key
	}
	var members []int
	var picks []core.CollectionItemPick
	for _, n := range films {
		members = append(members, n)
		picks = append(picks, core.CollectionItemPick{Ref: shelfGuardRef(n)})
		for reel := range shelfGuardFilmOf(n).reels {
			key, ok := core.PluginPartKey(keys[n], reel)
			if !ok {
				g.t.Fatalf("film %d has no key for reel %d", n, reel+1)
			}
			members = append(members, n)
			picks = append(picks, core.CollectionItemPick{Ref: shelfGuardRef(n), Part: key, Title: shelfGuardReel(n, reel), Index: reel + 1})
		}
	}
	tx, err := g.db.BeginTx(g.ctx, nil)
	if err != nil {
		g.t.Fatal(err)
	}
	defer tx.Rollback()
	if err := g.s.ReplaceCollectionPicksTx(g.ctx, tx, shelfGuardCollection, picks); err != nil {
		g.t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		g.t.Fatal(err)
	}
	return members
}

// keys returns the rating keys of films.
func (g *shelfGuard) keys(numbers []int) []core.RatingKey {
	g.t.Helper()
	if len(numbers) == 0 {
		return nil
	}
	refs := make([]core.ItemRef, len(numbers))
	for i, n := range numbers {
		refs[i] = shelfGuardRef(n)
	}
	rows, err := g.s.GetByRefs(g.ctx, refs)
	if err != nil {
		g.t.Fatal(err)
	}
	keys := make([]core.RatingKey, len(refs))
	for i, ref := range refs {
		if keys[i] = rows[ref].Item.Key; keys[i] == 0 {
			g.t.Fatalf("film %d has no key", numbers[i])
		}
	}
	return keys
}

// publishView records the policy viewer reads the collection view through,
// and returns the number of statements that took.
func (g *shelfGuard) publishView(viewer int64, policy libraryfilter.PluginTitlePolicy) int64 {
	g.t.Helper()
	rank := g.rank(viewer, policy)
	rank.CollectionID = shelfGuardCollection
	ctx, stats := store.WithQueryStats(g.ctx)
	if err := g.s.PublishShelfAdmission(ctx, viewer, shelfGuardLibrary, shelfGuardView, rank); err != nil {
		g.t.Fatal(err)
	}
	return stats.Queries()
}

// viewQuery is the request a shelf of the collection view makes for a page.
func (g *shelfGuard) viewQuery(viewer int64, policy libraryfilter.PluginTitlePolicy, sort string) BrowseQuery {
	rank := g.rank(viewer, policy)
	return BrowseQuery{
		LibraryID: shelfGuardLibrary, CollectionID: shelfGuardCollection, ViewerID: viewer, AnyLevel: true, Sort: sort,
		Limit: shelfGuardPage, NoTotal: true, MaxContentRating: policy.RatingCap, ShelfPolicy: &rank,
	}
}

// requireRows fails unless the index holds exactly the rows of these films:
// an entry and a posting per value for each film a library policy admits,
// and the same again for each member of the collection view, named by its
// film.
func (g *shelfGuard) requireRows(library, members []int) {
	g.t.Helper()
	var entries, postings int64
	for _, n := range slices.Concat(library, members) {
		entries++
		postings += int64(shelfGuardValues(n))
	}
	if rows := g.rows(); rows.entries != entries || rows.postings != postings {
		g.t.Fatalf("%+v, want %d entries and %d postings for %d films and %d members", rows, entries, postings, len(library), len(members))
	}
	if own := g.count("SELECT COUNT(*) FROM plugin_shelf_entry WHERE library_id=? AND collection_id=0", shelfGuardLibrary); own != int64(len(library)) {
		g.t.Fatalf("%d entries of the library itself, want %d", own, len(library))
	}
}

// A facet shelf of a collection view reads the posting run of its members,
// in the order of the page, and stops after a page. The rows it reads are
// bounded by the page, not by the members that have the value, at one size
// and at ten times that size. Only a member has rows for the view: one entry
// and a posting per value, whatever the library holds.
func TestShelfAdmissionCollectionFacetReadBound(t *testing.T) {
	for _, items := range []int{300, 3000} {
		t.Run(strconv.Itoa(items), func(t *testing.T) {
			g := newShelfGuard(t)
			g.picks = shelfGuardMaxPicks
			g.add(items)
			members := g.collect(func(n int) bool { return n%3 == 0 })
			viewers := []struct {
				name   string
				policy libraryfilter.PluginTitlePolicy
				cells  int
				id     int64
			}{
				{name: "every title", cells: 2},
				{name: "rating cap", policy: libraryfilter.PluginTitlePolicy{RatingCap: "PG-13"}, cells: 1},
			}
			// Nobody reads the library itself here, so only members have rows.
			for i := range viewers {
				viewers[i].id = g.viewer()
				g.publishView(viewers[i].id, viewers[i].policy)
			}
			g.pass()
			g.drain()
			g.requireBuilt()
			g.requireCurrent()
			g.requireLists("n:length:int:step:50", "v:genre")
			g.requireRows(nil, members)
			if rows := g.rows(); rows.policies != 2 || rows.cells != 2 {
				t.Fatalf("%+v, want 2 cells of 2 policies", rows)
			}

			filters := []struct {
				key    string
				values []string
				seeks  int
			}{
				{"genre", []string{"Documentary"}, 1},
				{"genre", []string{"Rare"}, 1},
				{"genre", []string{"Drama", "Comedy"}, 2},
				{"length", []string{"100..149"}, 1},
			}
			var shapes []shelfGuardShape
			for _, viewer := range viewers {
				var batch []BrowseQuery
				var want [][]string
				for _, filter := range filters {
					name := viewer.name + ", " + filter.key + "=" + strings.Join(filter.values, "|")
					q := g.facet(g.viewQuery(viewer.id, viewer.policy, "released"), filter.key, filter.values...)
					shapes = append(shapes, shelfGuardShape{name, q, true})
					plan, statements := g.statements(q)
					read := plan.shelfAdmission
					// Dated, dated before 1970, undated: three ranges of each run.
					if !read.served || len(read.seeks) != filter.seeks || len(read.cells) != viewer.cells || len(statements) != 3 {
						t.Fatalf("%s: served=%t with %d seeks over %d cells in %d statements; want %d seeks over %d cells in 3",
							name, read.served, len(read.seeks), len(read.cells), len(statements), filter.seeks, viewer.cells)
					}
					arms := len(read.cells) * len(read.seeks)
					bound := arms * (shelfGuardPage + 1)
					walked, size, matches := g.walked(read, g.admitted(plan))
					if walked > bound {
						t.Fatalf("%s: a range of release dates reads %d rows for a page of %d, want at most %d (the runs hold %d)",
							name, walked, shelfGuardPage, bound, size)
					}
					if matches == 0 && viewer.policy.RatingCap == "" {
						t.Fatalf("%s matches nothing, so it bounds nothing", name)
					}
					for _, statement := range statements {
						g.requireWalk(name, statement, shelfPostingIndex(0), "library_id=? AND cell=? AND list=? AND value=?", arms, bound, true)
					}

					ctx, stats := store.WithQueryStats(g.ctx)
					page, err := g.s.Browse(ctx, q)
					if err != nil {
						t.Fatal(err)
					}
					if !shelfGuardIndexed(stats) || stats.Writes() != 0 || stats.WriteTransactions() != 0 {
						t.Fatalf("%s: indexed=%t with %d writes", name, shelfGuardIndexed(stats), stats.Writes())
					}
					if stats.Queries() > shelfGuardBrowseStatements || stats.Rows() > shelfGuardBrowseRows {
						t.Fatalf("%s: %d statements and %d rows, want at most %d and %d",
							name, stats.Queries(), stats.Rows(), shelfGuardBrowseStatements, shelfGuardBrowseRows)
					}
					if filter.seeks == 1 && len(page.Items) != min(matches, shelfGuardPage) {
						t.Fatalf("%s: a page of %d items for %d matches", name, len(page.Items), matches)
					}
					batch, want = append(batch, q), append(want, shelfGuardIDs(page.Items))
					t.Logf("%s: %d matches in runs of %d rows; a range reads at most %d rows (bound %d); the page took %d statements and %d rows",
						name, matches, size, walked, bound, stats.Queries(), stats.Rows())
				}

				// The same shelves in one request. A collection shelf is read on
				// its own, so the request costs the sum of its shelves.
				ctx, stats := store.WithQueryStats(g.ctx)
				pages, err := g.s.BrowseBatch(ctx, batch)
				if err != nil {
					t.Fatal(err)
				}
				if !shelfGuardIndexed(stats) || stats.Writes() != 0 || stats.WriteTransactions() != 0 {
					t.Fatalf("%s: a batch of shelves: indexed=%t with %d writes", viewer.name, shelfGuardIndexed(stats), stats.Writes())
				}
				if ceiling := int64(shelfGuardBrowseStatements * len(batch)); stats.Queries() > ceiling {
					t.Fatalf("%s: a batch of %d shelves ran %d statements, want at most %d", viewer.name, len(batch), stats.Queries(), ceiling)
				}
				for i, page := range pages {
					if got := shelfGuardIDs(page.Items); !slices.Equal(got, want[i]) {
						t.Fatalf("%s in a batch\n got: %v\nwant: %v", shapes[len(shapes)-len(batch)+i].name, got, want[i])
					}
				}
				t.Logf("%s: a batch of %d shelves took %d statements and %d rows", viewer.name, len(batch), stats.Queries(), stats.Rows())

				// A shelf of one level of the view reads the same runs.
				level := g.facet(g.viewQuery(viewer.id, viewer.policy, "released"), "genre", "Documentary")
				level.AnyLevel, level.Level = false, "film"
				shapes = append(shapes, shelfGuardShape{viewer.name + ", genre=Documentary at one level", level, true})
			}
			g.requireSameAsExact(shapes, 3)

			// Other members: the rows follow the collection, through the
			// writer's own transaction or, past its budget, through online work.
			members = g.collect(func(n int) bool { return n%4 == 0 })
			g.s.submitShelfWork(shelfGuardLibrary)
			g.drain()
			g.requireBuilt()
			g.requireCurrent()
			g.requireRows(nil, members)
			g.requireSameAsExact(shapes, 3)
		})
	}
}

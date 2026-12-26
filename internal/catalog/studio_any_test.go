package catalog

import (
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
)

// Several studios match a title of any of them, counted once.
func TestBrowseAnyOfSeveralStudios(t *testing.T) {
	c := newChunkTestCatalog(t)
	ctx := t.Context()
	for i, studios := range [][]string{{"North"}, {"South"}, {"North", "South"}, {"East"}} {
		if err := c.UpsertTitle(ctx, core.Title{Key: core.MovieKey(int64(i + 1)), Type: core.TypeMovie, IDs: core.IDs{TMDB: int64(i + 1)},
			Title: studios[0], Released: time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC), Studios: studios}, true); err != nil {
			t.Fatal(err)
		}
	}
	for _, sort := range []core.SortOrder{core.SortTitle, core.SortRandom} {
		page, err := c.Browse(ctx, core.BrowseQuery{Filter: core.Filter{Type: core.TypeMovie, Studios: []string{"North", "South"}}, Sort: sort, Limit: 10})
		if err != nil || len(page.Items) != 3 || page.Total != 3 {
			t.Fatalf("%s: %d items of %d, %v; want 3 of 3", sort, len(page.Items), page.Total, err)
		}
	}
}

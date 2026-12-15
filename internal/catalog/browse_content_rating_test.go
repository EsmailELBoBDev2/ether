package catalog

import (
	"context"
	"slices"
	"testing"

	"github.com/braedonsaunders/ether/internal/core"
)

// Jellyfin/Emby "Parental rating" orders by the content-rating rank, and a
// group of studio rules ORs them (StudioIds or Studios with two studios).
func TestBrowseContentRatingSortAndAnyStudio(t *testing.T) {
	ctx := context.Background()
	c := newChunkTestCatalog(t)
	for i, x := range []struct {
		rating, studio string
	}{{"R", "Northlight"}, {"G", "Sunbeam"}, {"PG-13", "Northlight"}, {"PG", "Harbor"}} {
		ti := core.Title{
			Key: core.MovieKey(int64(8100 + i)), Type: core.TypeMovie, IDs: core.IDs{TMDB: int64(8100 + i)},
			Title: x.rating + " movie", SortTitle: x.rating + " movie", ContentRating: x.rating,
			Studios: []string{x.studio}, Popularity: float64(10 - i),
		}
		if err := c.UpsertTitle(ctx, ti, true); err != nil {
			t.Fatal(err)
		}
	}
	ratings := func(q core.BrowseQuery) []string {
		t.Helper()
		page, err := c.Browse(ctx, q)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, x := range page.Items {
			out = append(out, x.ContentRating)
		}
		return out
	}
	if got := ratings(core.BrowseQuery{Filter: core.Filter{Type: core.TypeMovie}, Sort: core.SortContentRating, Limit: 10}); !slices.Equal(got, []string{"G", "PG", "PG-13", "R"}) {
		t.Fatalf("ascending content rating %v", got)
	}
	if got := ratings(core.BrowseQuery{Filter: core.Filter{Type: core.TypeMovie}, Sort: core.SortContentRating, Desc: true, Limit: 10}); !slices.Equal(got, []string{"R", "PG-13", "PG", "G"}) {
		t.Fatalf("descending content rating %v", got)
	}
	anyStudio := core.FilterGroup{Operator: "or", Children: []core.FilterGroup{
		{Filter: &core.Filter{StudioFilters: []core.StringFilter{{Op: "==", Value: "Sunbeam"}}}},
		{Filter: &core.Filter{StudioFilters: []core.StringFilter{{Op: "==", Value: "Harbor"}}}},
	}}
	if got := ratings(core.BrowseQuery{Filter: core.Filter{Type: core.TypeMovie, Group: &anyStudio}, Sort: core.SortContentRating, Limit: 10}); !slices.Equal(got, []string{"G", "PG"}) {
		t.Fatalf("any of two studios %v", got)
	}
}

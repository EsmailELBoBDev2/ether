package catalog

import (
	"context"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
)

// D16: /Items imageTypes and the official-rating bounds are catalogue
// filter conditions, so the total, a second page and a random page are
// all filtered before anything is counted or cut.
func TestBrowseRequireImagesAndRatingBounds(t *testing.T) {
	ctx := context.Background()
	c := newChunkTestCatalog(t)
	show := core.ShowKey(31)
	items := []core.Title{
		{Key: core.MovieKey(41), Type: core.TypeMovie, Title: "Backdrop PG", BackdropPath: "/b1.jpg", ContentRating: "PG"},
		{Key: core.MovieKey(42), Type: core.TypeMovie, Title: "Poster PG-13", PosterPath: "/p2.jpg", ContentRating: "PG-13"},
		{Key: core.MovieKey(43), Type: core.TypeMovie, Title: "Logo R", LogoPath: "/l3.png", ContentRating: "R"},
		{Key: core.MovieKey(44), Type: core.TypeMovie, Title: "Plain G", ContentRating: "G"},
		{Key: core.MovieKey(45), Type: core.TypeMovie, Title: "Backdrop unrated", PosterPath: "/p5.jpg", BackdropPath: "/b5.jpg"},
		{Key: show, Type: core.TypeShow, Title: "Show", BackdropPath: "/bs.jpg", ContentRating: "TV-PG"},
		{Key: core.EpisodeKey(31, 1, 1), Type: core.TypeEpisode, ShowKey: show, Season: 1, Episode: 1, Title: "Still", StillPath: "/s1.jpg"},
		{Key: core.EpisodeKey(31, 1, 2), Type: core.TypeEpisode, ShowKey: show, Season: 1, Episode: 2, Title: "No still"},
	}
	for _, item := range items {
		item.Released = time.Now().AddDate(-2, 0, 0)
		if err := c.UpsertTitle(ctx, item, item.Type == core.TypeShow || item.Type == core.TypeMovie); err != nil {
			t.Fatal(err)
		}
	}
	keys := func(page core.Page) map[core.RatingKey]bool {
		out := map[core.RatingKey]bool{}
		for _, item := range page.Items {
			out[item.Key] = true
		}
		return out
	}
	browse := func(q core.BrowseQuery) core.Page {
		t.Helper()
		page, err := c.Browse(ctx, q)
		if err != nil {
			t.Fatalf("Browse %+v: %v", q.Filter, err)
		}
		return page
	}
	want := func(name string, page core.Page, total int, wantKeys ...core.RatingKey) {
		t.Helper()
		got := keys(page)
		if page.Total != total || len(got) != len(wantKeys) {
			t.Fatalf("%s: total %d keys %v, want total %d keys %v", name, page.Total, got, total, wantKeys)
		}
		for _, key := range wantKeys {
			if !got[key] {
				t.Fatalf("%s: keys %v, want %v", name, got, wantKeys)
			}
		}
	}

	backdropMovies := core.Filter{Type: core.TypeMovie, RequireImages: []string{"backdrop"}}
	first := browse(core.BrowseQuery{Filter: backdropMovies, Limit: 1})
	if first.Total != 2 || len(first.Items) != 1 {
		t.Fatalf("backdrop page 1: %+v", first)
	}
	second := browse(core.BrowseQuery{Filter: backdropMovies, Offset: 1, Limit: 1})
	if second.Total != 2 || len(second.Items) != 1 || second.Items[0].Key == first.Items[0].Key {
		t.Fatalf("backdrop page 2: %+v after %+v", second, first)
	}

	want("any-of poster or logo",
		browse(core.BrowseQuery{Filter: core.Filter{Type: core.TypeMovie, RequireImages: []string{"poster", "logo"}}, Limit: 10}),
		3, core.MovieKey(42), core.MovieKey(43), core.MovieKey(45))
	want("an episode's still is its poster",
		browse(core.BrowseQuery{Filter: core.Filter{Type: core.TypeEpisode, RequireImages: []string{"poster"}}, Limit: 10}),
		1, core.EpisodeKey(31, 1, 1))
	want("no show has a logo: empty, total 0",
		browse(core.BrowseQuery{Filter: core.Filter{Type: core.TypeShow, RequireImages: []string{"logo"}}, Limit: 10}),
		0)
	want("backdrop at most PG-13: the unrated one is above the bound in Ether's comparison",
		browse(core.BrowseQuery{Filter: core.Filter{Type: core.TypeMovie, RequireImages: []string{"backdrop"}, MaxContentRating: "PG-13"}, Limit: 10}),
		1, core.MovieKey(41))
	want("a rating required",
		browse(core.BrowseQuery{Filter: core.Filter{Type: core.TypeMovie, MinContentRating: "G"}, Limit: 10}),
		4, core.MovieKey(41), core.MovieKey(42), core.MovieKey(43), core.MovieKey(44))

	random := browse(core.BrowseQuery{Filter: backdropMovies, Sort: core.SortRandom, Limit: 10})
	want("random page", random, 2, core.MovieKey(41), core.MovieKey(45))
}

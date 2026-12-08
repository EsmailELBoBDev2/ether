package catalog

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
)

func TestHydrateAbsoluteEpisodes(t *testing.T) {
	ctx := context.Background()
	c := newChunkTestCatalog(t)
	aired := time.Date(2010, 1, 1, 0, 0, 0, 0, time.UTC)
	show := core.Title{Key: core.ShowKey(100), Type: core.TypeShow, Title: "Anime", LeafCount: 177, Released: aired}
	gapped := core.Title{Key: core.ShowKey(200), Type: core.TypeShow, Title: "Gapped", Released: aired}
	season := func(sh core.Title, n, count int) core.Title {
		return core.Title{Key: core.SeasonKey(sh.Key.TMDB(), n), Type: core.TypeSeason, ShowKey: sh.Key, Season: n, ChildCount: count, Title: "Season", Released: aired}
	}
	titles := []core.Title{show, gapped,
		// Specials (season 0) never count towards absolute numbers.
		season(show, 0, 30), season(show, 1, 61), season(show, 2, 77), season(show, 3, 39),
		// Season 2 of the gapped show has no known size.
		season(gapped, 1, 12), season(gapped, 2, 0), season(gapped, 3, 12),
	}
	if err := c.upsertMany(ctx, titles, upsertOpts{browsable: true}); err != nil {
		t.Fatal(err)
	}
	ep := func(sh core.Title, s, e int) core.Title {
		return core.Title{Key: core.EpisodeKey(sh.Key.TMDB(), s, e), Type: core.TypeEpisode, ShowKey: sh.Key, Season: s, Episode: e}
	}
	items := []core.Title{ep(show, 1, 7), ep(show, 3, 5), ep(show, 0, 2), ep(gapped, 3, 1), ep(gapped, 1, 3), ep(show, 3, 5)}
	if err := c.hydrateSlice(ctx, items); err != nil {
		t.Fatal(err)
	}
	for i, want := range []int{7, 61 + 77 + 5, 0, 0, 3, 61 + 77 + 5} {
		wantCount := 0
		if items[i].ShowKey == show.Key {
			wantCount = show.LeafCount
		}
		if got := items[i].ShowEpisodeCount; got != wantCount {
			t.Errorf("item %d: show episode count %d, want %d", i, got, wantCount)
		}
		if got := items[i].AbsoluteEpisode; got != want {
			t.Errorf("item %d S%dE%d: absolute %d, want %d", i, items[i].Season, items[i].Episode, got, want)
		}
	}
}

// TestHydrateAbsoluteEpisodesInArcSeasons covers anime TMDB splits into
// story-arc seasons that keep absolute episode numbers ("One Piece"): the
// in-season number is already counted from the series start, so it must not
// have the prior seasons' total added again. A normally numbered season of
// the same show must still number additively.
func TestHydrateAbsoluteEpisodesInArcSeasons(t *testing.T) {
	ctx := context.Background()
	c := newChunkTestCatalog(t)
	aired := time.Date(2010, 1, 1, 0, 0, 0, 0, time.UTC)
	show := core.Title{Key: core.ShowKey(37854), Type: core.TypeShow, Title: "One Piece", Released: aired}
	season := func(n, count int) core.Title {
		return core.Title{Key: core.SeasonKey(37854, n), Type: core.TypeSeason, ShowKey: show.Key, Season: n, ChildCount: count, Title: "Season", Released: aired}
	}
	titles := []core.Title{show,
		season(1, 61), season(2, 16),
		// Season 3 holds absolute episodes 78-82 (count 5): 78 > 5, so the
		// number is absolute and must stay 78, not 61+16+78 = 155.
		season(3, 5),
	}
	if err := c.upsertMany(ctx, titles, upsertOpts{browsable: true}); err != nil {
		t.Fatal(err)
	}
	ep := func(s, e int) core.Title {
		return core.Title{Key: core.EpisodeKey(37854, s, e), Type: core.TypeEpisode, ShowKey: show.Key, Season: s, Episode: e}
	}
	items := []core.Title{ep(3, 78), ep(3, 82), ep(1, 5), ep(2, 3)}
	if err := c.hydrateSlice(ctx, items); err != nil {
		t.Fatal(err)
	}
	// Arc season 3 numbers are already absolute; season 1/2 stay additive.
	for i, want := range []int{78, 82, 5, 61 + 3} {
		if got := items[i].AbsoluteEpisode; got != want {
			t.Errorf("item %d S%dE%d: absolute %d, want %d", i, items[i].Season, items[i].Episode, got, want)
		}
	}
}

func TestHydrateSeasonParentsDoesNotReadSiblingSeasons(t *testing.T) {
	ctx := context.Background()
	c := newChunkTestCatalog(t)
	show := core.Title{Key: core.ShowKey(100), Type: core.TypeShow, Title: "Parent", ContentRating: "PG", Keywords: []string{"inherited"}, AlternativeTitles: []string{"Alias"}, Released: time.Date(2010, 1, 1, 0, 0, 0, 0, time.UTC)}
	titles := []core.Title{show}
	for n := 1; n <= 3; n++ {
		titles = append(titles, core.Title{Key: core.SeasonKey(100, n), Type: core.TypeSeason, ShowKey: show.Key, Season: n, ChildCount: 10, Released: show.Released})
	}
	if err := c.upsertMany(ctx, titles, upsertOpts{browsable: true}); err != nil {
		t.Fatal(err)
	}
	items := []core.Title{titles[1], titles[2]}
	if err := c.hydrateShows(ctx, items); err != nil {
		t.Fatal(err)
	}
	for _, item := range items {
		if item.ShowTitle != "Parent" || item.ContentRating != "PG" || !slices.Equal(item.Keywords, []string{"inherited"}) || !slices.Equal(item.ShowAlternativeTitles, []string{"Alias"}) {
			t.Fatalf("lost inherited policy or display facts: %+v", item)
		}
	}

	other := core.ShowKey(200)
	if err := c.upsertMany(context.Background(), []core.Title{
		{Key: other, Type: core.TypeShow, Title: "Numbered", ContentRating: "TV-14", Released: show.Released},
		{Key: core.SeasonKey(200, 1), Type: core.TypeSeason, ShowKey: other, Season: 1, ChildCount: 7, Released: show.Released},
		{Key: core.SeasonKey(200, 2), Type: core.TypeSeason, ShowKey: other, Season: 2, ChildCount: 9, Released: show.Released},
	}, upsertOpts{browsable: true}); err != nil {
		t.Fatal(err)
	}
	mixed := []core.Title{titles[1], {Key: core.EpisodeKey(200, 2, 3), Type: core.TypeEpisode, ShowKey: other, Season: 2, Episode: 3}}
	if err := c.hydrateShows(context.Background(), mixed); err != nil {
		t.Fatal(err)
	}
	if mixed[0].ContentRating != "PG" || mixed[0].ShowTitle != "Parent" || !slices.Equal(mixed[0].Keywords, []string{"inherited"}) || !slices.Equal(mixed[0].ShowAlternativeTitles, []string{"Alias"}) || mixed[1].AbsoluteEpisode != 10 || mixed[1].ContentRating != "TV-14" || mixed[1].ShowTitle != "Numbered" {
		t.Fatalf("mixed page lost policy, presentation or numbering: %+v", mixed)
	}
}

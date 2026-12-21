package catalog

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/reqmemo"
	"github.com/braedonsaunders/ether/internal/store"
)

func TestLibraryRowFactBatchPreservesBrowseWindows(t *testing.T) {
	c := newChunkTestCatalog(t)
	now := time.Date(2025, 6, 1, 12, 0, 0, 0, time.UTC)
	c.SetNow(func() time.Time { return now })
	ctx := t.Context()
	premiere, aired := now.AddDate(-1, 0, 0), now.AddDate(0, 0, -2)
	movie, show, other, adult := core.MovieKey(11), core.ShowKey(22), core.ShowKey(33), core.MovieKey(44)
	seed := []core.Title{
		{Key: movie, Type: core.TypeMovie, Title: "Film", Released: premiere, Genres: []string{"Drama"}, AlternativeTitles: []string{"Film title"}},
		{Key: show, Type: core.TypeShow, Title: "Series", Released: premiere, Keywords: []string{"mystery"}, Cast: []core.Person{{Name: "Actor", TMDB: 12}}},
		{Key: other, Type: core.TypeShow, Title: "Another series", Released: premiere, Studios: []string{"Studio"}},
		{Key: adult, Type: core.TypeMovie, Title: "Adult film", Released: premiere, Adult: true},
		{Key: core.SeasonKey(22, 1), Type: core.TypeSeason, Title: "Season", ShowKey: show, Season: 1, Released: aired},
		{Key: core.EpisodeKey(22, 1, 1), Type: core.TypeEpisode, Title: "Pilot", ShowKey: show, Season: 1, Episode: 1, Released: aired},
	}
	if err := c.upsertMany(ctx, seed, upsertOpts{browsable: true, detail: true}); err != nil {
		t.Fatal(err)
	}
	read := func(ctx context.Context, batch bool) [][]core.Title {
		t.Helper()
		browse, counts := c.DeferSearchShowCounts(ctx)
		var complete func([][]core.Title) error
		if batch {
			browse, complete = c.DeferLibraryRowFacts(browse)
		}
		var pages [][]core.Title
		for _, filter := range []core.Filter{
			{Type: core.TypeMovie, IncludeKeys: []core.RatingKey{adult, movie}},
			{Type: core.TypeShow, IncludeKeys: []core.RatingKey{other, show}},
			{Type: core.TypeShow, IncludeKeys: []core.RatingKey{show}},
		} {
			filter.LocalOnly, filter.KnownAddedDate = true, true
			page, err := c.Browse(browse, core.BrowseQuery{Filter: filter, Sort: core.SortAdded, Desc: true, Limit: 10, NoTotal: true})
			if err != nil {
				t.Fatal(err)
			}
			pages = append(pages, page.Items)
		}
		if complete != nil {
			if err := complete(pages); err != nil {
				t.Fatal(err)
			}
		}
		for _, page := range pages {
			if err := counts(page); err != nil {
				t.Fatal(err)
			}
		}
		return pages
	}
	want := read(WithFreshPageTitleSnapshots(reqmemo.With(ctx)), false)
	measured, stats := store.WithQueryStats(WithFreshPageTitleSnapshots(reqmemo.With(ctx)))
	stats.TrackAllStatements()
	got := read(measured, true)
	if len(got[0]) != 1 || got[0][0].Key != movie || len(got[1]) != 2 || got[1][0].Key != show ||
		!got[1][0].AddedAt.Equal(aired) || len(got[2]) != 1 || got[2][0].Key != show {
		t.Fatalf("wrong library windows: %+v", got)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("batched windows differ from independent browses\ngot:  %+v\nwant: %+v", got, want)
	}
	var reads int64
	for _, stmt := range stats.Statements() {
		if strings.Contains(stmt.SQL, "SELECT key, tag, a, b, c, d, e, f, g, extra, cinema") {
			reads += stmt.Count
		}
	}
	if reads != 1 {
		t.Fatalf("full title fact reads = %d, want one across three windows", reads)
	}
}

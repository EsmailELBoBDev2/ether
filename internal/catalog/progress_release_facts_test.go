package catalog

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
)

func TestProgressReleaseFactsBatchMaintainsTitleFacts(t *testing.T) {
	c := newChunkTestCatalog(t)
	now := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	c.SetNow(func() time.Time { return now })
	premiere := now.Add(-7 * 24 * time.Hour)
	var shows []core.RatingKey
	var groups [][]core.Title
	for _, id := range []int64{101, 102, 103} {
		show := core.ShowKey(id)
		season := core.Title{Key: core.SeasonKey(id, 1), Type: core.TypeSeason, ShowKey: show, Season: 1, Title: "Season", Released: premiere}
		episode := core.Title{
			Key: core.EpisodeKey(id, 1, 1), Type: core.TypeEpisode, ShowKey: show, Season: 1, Episode: 1,
			Title: "Episode", Released: premiere, Genres: []string{"Drama"},
			Directors: []core.Person{{TMDB: id, Name: "Director"}},
		}
		if err := c.UpsertDetailedTitles(t.Context(), []core.Title{
			{Key: show, Type: core.TypeShow, Title: "Series", Released: premiere}, season, episode,
		}); err != nil {
			t.Fatal(err)
		}
		shows = append(shows, show)
		episode.Genres, episode.Directors = nil, nil
		episode.EpisodeAirDate = premiere
		// The parent and its episode are hydrated separately, as in the
		// deck's season and episode list calls. Repeated keys keep their facts.
		groups = append(groups, []core.Title{season}, []core.Title{episode, episode})
	}
	read := func(batch bool) ([][]core.Title, int64) {
		t.Helper()
		ctx, stats := store.WithQueryStats(t.Context())
		stats.TrackAllStatements()
		if batch {
			ctx = c.WithProgressReleaseFacts(ctx, shows[:2])
		}
		details := make([][]core.Title, 0, len(groups))
		for _, group := range groups {
			titles := append([]core.Title(nil), group...)
			if err := c.hydrateSlice(ctx, titles); err != nil {
				t.Fatal(err)
			}
			details = append(details, titles)
		}
		var reads int64
		for _, stmt := range stats.Statements() {
			if strings.Contains(stmt.SQL, "SELECT key, tag, a, b, c, d, e, f, g, extra, cinema FROM") {
				reads += stmt.Count
			}
		}
		return details, reads
	}
	want, before := read(false)
	got, after := read(true)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("prepared facts differ from point facts:\n got %+v\nwant %+v", got, want)
	}
	if before != 6 || after != 3 {
		t.Fatalf("fact reads before/after = %d/%d, want 6/3 (one batch and two misses)", before, after)
	}

	prepared := c.WithProgressReleaseFacts(t.Context(), shows[:2])
	episode := groups[1][0]
	episode.Genres = []string{"Comedy"}
	if err := c.UpsertDetailedTitles(t.Context(), []core.Title{episode}); err != nil {
		t.Fatal(err)
	}
	current := []core.Title{groups[1][0]}
	if err := c.hydrateSlice(prepared, current); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(current[0].Genres, episode.Genres) {
		t.Fatalf("prepared facts hid an updated episode: genres = %v, want %v", current[0].Genres, episode.Genres)
	}
}

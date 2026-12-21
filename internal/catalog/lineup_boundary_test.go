package catalog

import (
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
)

func TestNextLineupBoundary(t *testing.T) {
	c := newChunkTestCatalog(t)
	ctx := t.Context()
	now := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	add := func(key core.RatingKey, kind core.MediaType, at time.Time) {
		t.Helper()
		if err := c.UpsertTitle(ctx, core.Title{Key: key, Type: kind, Title: "Lineup title", Released: at}, false); err != nil {
			t.Fatal(err)
		}
	}
	check := func(at time.Time, cfg config.Availability, want time.Time) {
		t.Helper()
		got, err := c.NextLineupBoundary(ctx, at, cfg)
		if err != nil || !got.Equal(want) {
			t.Fatalf("next lineup boundary at %v: got %v (%v), want %v", at, got, err, want)
		}
	}
	immediate := config.Availability{Mode: config.ModeImmediate}
	check(now, immediate, time.Time{})
	air := now.Add(time.Hour)
	add(core.EpisodeKey(99, 1, 1), core.TypeEpisode, air)
	check(now, immediate, air)
	check(air, immediate, time.Time{})
	playableShows := config.Availability{MovieMode: config.ModeImmediate, ShowMode: config.ModePlayable}
	check(air, playableShows, air.Add(24*time.Hour))

	movie := core.MovieKey(101)
	add(movie, core.TypeMovie, now.Add(-180*24*time.Hour))
	home := now.Add(-24*time.Hour + 10*time.Minute)
	if _, err := c.db.ExecContext(ctx, "INSERT INTO catalog_home_release(key,checked,earliest_ts) VALUES (?,1,?)", movie, home.Unix()); err != nil {
		t.Fatal(err)
	}
	check(now, config.Availability{Mode: config.ModeDigital, HomeReleaseOffsetDays: 1}, now.Add(10*time.Minute))
}

func TestNextBrowseBoundarySharesSameSecondProbe(t *testing.T) {
	c := newChunkTestCatalog(t)
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	availability := config.Availability{Mode: config.ModeImmediate}
	check := func(at, want time.Time, reads bool) {
		t.Helper()
		ctx, stats := store.WithQueryStats(t.Context())
		got, err := c.NextBrowseBoundary(ctx, at, availability, false)
		if err != nil || !got.Equal(want) || (stats.Queries() != 0) != reads {
			t.Fatalf("at %s: got boundary %s, queries %d, err %v, want %s and probe=%t", at, got, stats.Queries(), err, want, reads)
		}
	}
	check(now, time.Time{}, true)
	check(now.Add(time.Millisecond), time.Time{}, false)
	future := now.Add(time.Minute)
	if err := c.UpsertTitle(t.Context(), core.Title{Key: core.MovieKey(3), Type: core.TypeMovie, Title: "Premiere", Released: future}, true); err != nil {
		t.Fatal(err)
	}
	check(now, future, true)
	check(now.Add(time.Second), future, true)
	check(future, time.Time{}, true)
}

func TestNextBrowseBoundaryKeepsNativeReleaseAndGateInstants(t *testing.T) {
	c := newChunkTestCatalog(t)
	ctx := t.Context()
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	for _, row := range []struct {
		key              core.RatingKey
		kind             core.MediaType
		release, lastAir int64
		browsable, adult int
	}{
		{core.MovieKey(1), core.TypeMovie, now.Add(time.Second).Unix(), 0, 1, 1},
		{core.MovieKey(2), core.TypeMovie, 0, 0, 1, 0},
		{core.MovieKey(3), core.TypeMovie, now.Add(time.Minute).Unix(), 0, 1, 0},
		{core.ShowKey(4), core.TypeShow, now.Add(2 * time.Minute).Unix(), now.Add(5 * time.Minute).Unix(), 1, 0},
		{core.SeasonKey(4, 1), core.TypeSeason, now.Add(3 * time.Minute).Unix(), 0, 0, 0},
		{core.EpisodeKey(4, 1, 1), core.TypeEpisode, now.Add(4 * time.Minute).Unix(), 0, 0, 0},
		{core.ShowKey(5), core.TypeShow, now.Add(-24*time.Hour + 6*time.Minute).Unix(), 0, 0, 0},
		{core.MovieKey(6), core.TypeMovie, now.Add(-2*time.Hour + 7*time.Minute).Unix(), 0, 0, 0},
		{core.EpisodeKey(5, 1, 1), core.TypeEpisode, now.Add(-24*time.Hour + 8*time.Minute).Unix(), 0, 0, 0},
	} {
		if _, err := c.db.ExecContext(ctx, `INSERT INTO catalog_titles(key,type,released_ts,last_air_ts,browsable,adult)
			VALUES (?,?,?,?,?,?)`, row.key, row.kind, row.release, row.lastAir, row.browsable, row.adult); err != nil {
			t.Fatal(err)
		}
	}
	c.SetConsoleGateFilter(func() core.Filter {
		return core.Filter{
			GatePolicy: "test", GateNow: now.Unix(), GateShowAired: true,
			MovieGateCutoff: now.Add(-2 * time.Hour).Unix(), ShowGateCutoff: now.Add(-24 * time.Hour).Unix(),
		}
	})
	availability := config.Availability{MovieMode: config.ModeImmediate, ShowMode: config.ModePlayable}
	for i := range 8 {
		at := now.Add(time.Duration(i) * time.Minute)
		want := at.Add(time.Minute)
		got, err := c.NextBrowseBoundary(ctx, at, availability, false)
		if err != nil || !got.Equal(want) {
			t.Fatalf("at %s: boundary %s, err %v, want %s", at, got, err, want)
		}
	}
}

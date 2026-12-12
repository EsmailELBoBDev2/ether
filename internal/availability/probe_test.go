package availability

import (
	"context"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/core"
)

func probeFixture(t *testing.T, digital time.Duration) (*fixture, *int, *error) {
	t.Helper()
	x := setup(t)
	x.c.Availability.Verify = false
	x.c.Availability.CatchUp = false
	title := x.cat.titles[core.MovieKey(1)]
	title.Released = x.now.Add(-20 * 24 * time.Hour)
	title.IDs.IMDB = "tt0000001"
	x.cat.titles[title.Key] = title
	x.s.d.Catalog = probeCatalog{fakeCatalog: x.cat, homes: map[core.RatingKey]time.Time{title.Key: x.now.Add(digital)}}
	searches := new(int)
	fail := new(error)
	x.s.d.Search = func(context.Context, core.SearchRequest) ([]core.Release, error) {
		*searches++
		return nil, *fail
	}
	return x, searches, fail
}

func (x *fixture) cycleFor(t *testing.T, d time.Duration) {
	t.Helper()
	for end := x.now.Add(d); x.now.Before(end); x.now = x.now.Add(time.Minute) {
		if err := x.s.Cycle(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
}

func TestProbeDueFiltersEpisodesByShowMode(t *testing.T) {
	for _, tc := range []struct {
		mode         string
		wantEpisodes int
	}{
		{mode: config.ModePlayable, wantEpisodes: 1},
		{mode: config.ModeImmediate, wantEpisodes: 0},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			// setup uses store.OpenTest, which selects PostgreSQL when
			// ETHER_TEST_POSTGRES is set.
			x := setup(t)
			x.c.Availability.ShowMode = tc.mode
			movie := x.cat.titles[core.MovieKey(1)]
			episode := core.Title{
				Key: core.EpisodeKey(2, 1, 1), Type: core.TypeEpisode,
				Title: "Episode", ShowTitle: "Series", Season: 1, Episode: 1,
				Released: movie.Released,
			}
			x.cat.titles[episode.Key] = episode
			searches := map[core.MediaType]int{}
			x.s.d.Search = func(_ context.Context, req core.SearchRequest) ([]core.Release, error) {
				searches[req.Type]++
				return nil, nil
			}
			ctx := t.Context()
			policy := x.s.discoverySnapshot().gatePolicy
			for _, title := range []core.Title{movie, episode} {
				_, err := x.s.db.ExecContext(ctx, `INSERT INTO availability_title_checks(rating_key,kind,next_check,anchor_ts,gate_policy) VALUES(?,?,?,?,?)`,
					int64(title.Key), string(title.Type), x.now.Unix(), title.Released.Unix(), policy)
				if err != nil {
					t.Fatal(err)
				}
			}
			if err := x.s.probeDue(ctx, false); err != nil {
				t.Fatal(err)
			}
			if movies, episodes := searches[core.TypeMovie], searches[core.TypeEpisode]; movies != 1 || episodes != tc.wantEpisodes {
				t.Fatalf("searched for %d movies and %d episodes, want 1 movie and %d episodes", movies, episodes, tc.wantEpisodes)
			}
		})
	}
}

func TestProbeCompletesOnceThenUsesFeed(t *testing.T) {
	x, searches, _ := probeFixture(t, 0)
	x.cycleFor(t, time.Minute)
	if *searches == 0 {
		t.Fatal("due title did not get a first look")
	}
	before := *searches
	x.now = x.now.Add(8 * time.Hour)
	x.cycleFor(t, time.Minute)
	if *searches != before {
		t.Fatal("completed first look was repeated")
	}
}

// A search that timed out backs off for probeRetry; a spent budget stays due.
func TestProbeRetriesIncompleteFirstLookOnce(t *testing.T) {
	for _, failure := range []error{context.DeadlineExceeded, core.ErrBudgetExhausted} {
		t.Run(failure.Error(), func(t *testing.T) {
			x, searches, answer := probeFixture(t, 0)
			*answer = failure
			x.cycleFor(t, time.Minute)
			first := *searches
			row, err := x.s.titleCheck(t.Context(), core.MovieKey(1))
			if err != nil || row.next.IsZero() || first == 0 {
				t.Fatalf("first look did not queue its retry: %+v %v", row, err)
			}
			x.now = row.next
			x.cycleFor(t, time.Minute)
			second := *searches
			row, err = x.s.titleCheck(t.Context(), core.MovieKey(1))
			if err != nil || !row.next.IsZero() || second <= first {
				t.Fatalf("first look was not settled after retry: %+v %v", row, err)
			}
			x.now = x.now.Add(3 * time.Hour)
			x.cycleFor(t, time.Minute)
			if *searches != second {
				t.Fatal("asked again after the one retry")
			}
		})
	}
}

func TestWatchlistCarriesGateAfterFeedGenerationChange(t *testing.T) {
	x, searches, _ := probeFixture(t, 0)
	x.c.Availability.MovieMode = config.ModePlayable
	ctx := t.Context()
	title := x.cat.titles[core.MovieKey(1)]
	if err := x.s.openGate(ctx, x.s.currentGatePolicy(), title.Key, x.f.sources[0].ID, x.now.Unix()); err != nil {
		t.Fatal(err)
	}
	x.f.sources[0].Generation = "replacement"
	ready, handled, err := x.s.WatchlistEvidence(ctx, &title)
	if err != nil || !ready || !handled {
		t.Fatalf("watchlist result ready=%v handled=%v err=%v", ready, handled, err)
	}
	if err := x.s.probeDue(ctx, false); err != nil {
		t.Fatal(err)
	}
	if *searches != 0 {
		t.Fatal("the carried gate triggered a fresh probe")
	}
}

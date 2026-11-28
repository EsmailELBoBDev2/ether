package trakt

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/state"
	"github.com/braedonsaunders/ether/internal/store"
)

type progressTestCatalog struct{}

func (progressTestCatalog) KeysByProviderID(_ context.Context, provider, id string, types []core.MediaType) ([]core.RatingKey, error) {
	n, _ := strconv.ParseInt(id, 10, 64)
	if provider == "tmdb" && types[0] == core.TypeMovie && n > 0 && n < 10 {
		return []core.RatingKey{core.MovieKey(n)}, nil
	}
	return nil, nil
}

func (progressTestCatalog) StoredTitle(_ context.Context, key core.RatingKey) (*core.Title, error) {
	return &core.Title{Key: key, Type: core.TypeMovie, IDs: core.IDs{TMDB: key.TMDB()}, Runtime: 100 * time.Minute}, nil
}

func TestTraktProgressImport(t *testing.T) {
	ctx := context.Background()
	db, err := store.OpenMemory(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	start := time.Date(2026, 2, 3, 4, 0, 0, 0, time.UTC)
	now := start
	old := start.Add(-time.Hour)
	st := state.New(db, state.Options{Now: func() time.Time { return now }})
	var phase atomic.Int32
	movie := func(id, tmdb int64, at time.Time, playback bool, progress float64) progressItem {
		item := progressItem{ID: id, Movie: traktTitle{Title: "Film", IDs: traktIDs{Trakt: tmdb + 1000, TMDB: tmdb}}}
		if playback {
			item.Paused, item.Progress = at, progress
		} else {
			item.Watched = at
		}
		return item
	}
	first := movie(11, 1, start.Add(10*time.Second), false, 0)
	older := movie(10, 2, old, false, 0)
	newest := movie(12, 3, start.Add(2*time.Minute), false, 0)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		respond := func(value any) { _ = json.NewEncoder(w).Encode(value) }
		p := phase.Load()
		switch r.URL.Path {
		case "/sync/last_activities":
			watched, paused := start.Add(time.Minute), start.Add(time.Minute)
			if p >= 2 {
				watched = start.Add(3 * time.Minute)
			}
			if p == 3 {
				watched, paused = start.Add(35*time.Minute), start.Add(35*time.Minute)
			}
			respond(progressActivities{Movies: activityTimes{Watched: watched, Paused: paused}})
		case "/sync/history/movies":
			switch {
			case p == 0:
				w.Header().Set("X-Pagination-Item-Count", "2")
				respond([]progressItem{first, older})
			case p == 2 && r.URL.Query().Get("page") == "1":
				w.Header().Set("X-Pagination-Item-Count", "3")
				w.Header().Set("X-Pagination-Page-Count", "2")
				respond([]progressItem{newest, first})
			case p == 3:
				w.Header().Set("X-Pagination-Item-Count", "2")
				respond([]progressItem{newest, first})
			default:
				t.Errorf("history read outside its changed prefix in phase %d", p)
				w.WriteHeader(http.StatusBadRequest)
			}
		case "/sync/playback/movies":
			switch p {
			case 0:
				respond([]progressItem{
					movie(21, 4, start.Add(10*time.Second), true, 40),
					movie(22, 5, old, true, 20),
					movie(23, 6, old, true, 50),
					movie(24, 99, old, true, 50),
					movie(25, 7, old, true, 50),
				})
			case 3:
				respond([]progressItem{})
			default:
				t.Errorf("untouched playback fetched in phase %d", p)
				w.WriteHeader(http.StatusBadRequest)
			}
		default:
			t.Errorf("unexpected Trakt route %s", r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer server.Close()

	c := New(Options{Config: config.Trakt{Enabled: true, ClientID: "fixture"}, DB: db,
		State: st, ProgressCatalog: progressTestCatalog{}, BaseURL: server.URL,
		Now: func() time.Time { return now },
		PlaybackActivity: func(context.Context, int64) map[core.RatingKey]time.Time {
			return map[core.RatingKey]time.Time{core.MovieKey(7): start}
		},
	})
	defer c.Close()
	if err := c.saveTokens(ctx, Tokens{UserID: 1, AccessToken: "fixture"}); err != nil {
		t.Fatal(err)
	}
	tokens, _, err := c.Tokens(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Scrobble(ctx, 1, core.MovieKey(1)); err != nil {
		t.Fatal(err)
	}
	for _, id := range []int64{4, 5} {
		if err := st.Progress(ctx, 1, core.MovieKey(id), 30*time.Minute, 100*time.Minute, "paused"); err != nil {
			t.Fatal(err)
		}
	}
	// A delayed stop for a previous position must not replace the newer
	// local resume, even when Trakt timestamps the stop later than Ether.
	c.recordProgressEcho(ctx, 1, core.MovieKey(4), tokens.linkID, true, 40)
	unsub := c.SubscribeTo(st)
	status := func(id int64) core.WatchStatus {
		t.Helper()
		got, err := st.Get(ctx, 1, core.MovieKey(id))
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	check := func(p int32) {
		t.Helper()
		phase.Store(p)
		now = start.Add(time.Duration(p+1) * 10 * time.Minute)
		if err := c.checkProgress(ctx, 1, true); err != nil {
			t.Fatal(err)
		}
	}
	check(0)
	if !status(1).LastViewedAt.Equal(start) || status(4).ViewOffset != 30*time.Minute || status(5).ViewOffset != 30*time.Minute || status(7).ViewOffset != 0 {
		t.Fatal("local watch, scrobble echo or newer local playback was overwritten")
	}
	if status(2).ViewCount == 0 || status(6).ViewOffset != 50*time.Minute {
		t.Fatal("remote watch or resume was not imported")
	}
	syncStatus, err := c.progressStatus(ctx, 1)
	if err != nil || syncStatus.UnmatchedCount != 1 {
		t.Fatalf("unmatched status: %+v, %v", syncStatus, err)
	}
	check(1)
	check(2)
	if status(3).ViewCount == 0 {
		t.Fatal("incremental history did not apply the new play")
	}
	unsub()
	if err := st.Progress(ctx, 1, core.MovieKey(5), 45*time.Minute, 100*time.Minute, "paused"); err != nil {
		t.Fatal(err)
	}
	defer c.SubscribeTo(st)()
	check(3)
	if status(5).ViewOffset != 45*time.Minute {
		t.Fatal("a disappeared playback entry erased local activity since the previous snapshot")
	}
	if status(2).ViewCount != 0 || status(6).ViewOffset != 0 {
		t.Fatal("remote history and playback removals did not clear state")
	}
	if len(c.queue) != 0 || importQueueCount(t, c) != 0 {
		t.Fatal("imported account changes were queued for upload")
	}
}

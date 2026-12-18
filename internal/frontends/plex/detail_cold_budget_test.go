package plex

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/catalog"
	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/reqmemo"
	"github.com/braedonsaunders/ether/internal/state"
	"github.com/braedonsaunders/ether/internal/store"
	"github.com/braedonsaunders/ether/internal/tmdb"
)

type coldDetailProvider struct {
	catalog.TMDB
	release     chan struct{}
	started     *atomic.Int64
	firstFill   chan struct{}
	foreground  atomic.Int64
	shows       atomic.Int64
	mu          sync.Mutex
	seasons     map[int]int
	seasonCount int
	staleCounts bool
}

func (p *coldDetailProvider) TVDetails(ctx context.Context, id int64) (*tmdb.TVDetails, error) {
	if store.QueryStatsFrom(ctx) != nil {
		p.foreground.Add(1)
	}
	p.shows.Add(1)
	d := &tmdb.TVDetails{TVShow: tmdb.TVShow{ID: id, Name: "Cold Show", FirstAirDate: "2000-01-01"}, NumberOfSeasons: p.seasonCount, NumberOfEpisodes: p.seasonCount * 40, Status: "Ended"}
	for n := 1; n <= p.seasonCount; n++ {
		count := 40
		if p.staleCounts && n <= 2 {
			count += 3 - 2*n
		}
		d.Seasons = append(d.Seasons, tmdb.SeasonSummary{SeasonNumber: n, Name: fmt.Sprint("Season ", n), AirDate: "2000-01-01", EpisodeCount: count})
	}
	return d, nil
}
func (p *coldDetailProvider) SeasonDetails(ctx context.Context, id int64, n int) (*tmdb.SeasonDetails, error) {
	foreground := store.QueryStatsFrom(ctx) != nil
	if foreground {
		p.foreground.Add(1)
	}
	if p.started != nil && p.started.Add(1) == 1 {
		close(p.firstFill)
	}
	if !foreground || p.started != nil {
		select {
		case <-p.release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	p.mu.Lock()
	p.seasons[n]++
	p.mu.Unlock()
	d := &tmdb.SeasonDetails{SeasonNumber: n, Name: fmt.Sprint("Season ", n), AirDate: "2000-01-01"}
	for e := 1; e <= 40; e++ {
		date := "2000-01-01"
		if p.staleCounts && n == 1 {
			switch e {
			case 39:
				date = ""
			case 40:
				date = "2120-01-01"
			}
		}
		d.Episodes = append(d.Episodes, tmdb.Episode{SeasonNumber: n, EpisodeNumber: e, Name: fmt.Sprint("Episode ", e), AirDate: date, ShowID: id})
	}
	return d, nil
}

func TestColdDetailFamilyBudget(t *testing.T) {
	for _, suffix := range []string{"", "/children", "/grandchildren", "/allLeaves"} {
		for _, local := range []bool{false, true} {
			t.Run(fmt.Sprintf("local=%t%s", local, suffix), func(t *testing.T) {
				db := store.OpenTest(t)
				explicitLeaves := suffix == "/grandchildren" || suffix == "/allLeaves"
				seasonList := suffix == "/children"
				seasonCount := 30
				if explicitLeaves {
					seasonCount = 2
				}
				p := &coldDetailProvider{release: make(chan struct{}), seasons: map[int]int{}, seasonCount: seasonCount, staleCounts: seasonList}
				c, err := catalog.New(db, p, config.Catalog{}, nil, catalog.WithNow(func() time.Time { return fixedNow }))
				if err != nil {
					t.Fatal(err)
				}
				released := false
				if explicitLeaves || seasonList {
					close(p.release)
					released = true
				}
				defer func() {
					if !released {
						close(p.release)
					}
					c.WaitRefreshes()
				}()
				show := core.Title{Key: core.ShowKey(7331), IDs: core.IDs{TMDB: 7331}, Type: core.TypeShow, Title: "Cold Show", Released: fixedNow.Add(-48 * time.Hour)}
				f := newFixture(func(d *testServerDeps) {
					d.Catalog = c
					d.State = state.New(db, state.Options{})
					d.DB = db
					d.DisableEnrichment = true
					d.Recommender = nil
					d.HomeCache = &testHomeCache{NoProviderWait: func(ctx context.Context) context.Context {
						if local {
							return core.WithLocalResponse(catalog.WithReadWaitBudget(ctx, 0))
						}
						return ctx
					}}
				})
				defer f.srv.Close()
				allowProvisionalCounts := seasonList
				call := func(route string) *store.QueryStats {
					ctx, stats := store.WithQueryStats(reqmemo.With(context.Background()))
					r := httptest.NewRequest("GET", route, nil).WithContext(ctx)
					r.Header.Set("X-Plex-Token", ownerToken)
					r.Header.Set("Accept", "application/json")
					w := httptest.NewRecorder()
					f.srv.ServeHTTP(w, r)
					if w.Code != 200 {
						t.Fatalf("%s: status=%d %s", route, w.Code, w.Body)
					}
					if seasonList {
						if stats.Writes() != 0 {
							t.Fatalf("season list made %d writes", stats.Writes())
						}
						var result struct{ MediaContainer pageContainer }
						if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
							t.Fatal(err)
						}
						if got := len(result.MediaContainer.Metadata); got != seasonCount {
							t.Fatalf("season list has %d seasons, want %d", got, seasonCount)
						}
						if allowProvisionalCounts && w.Header().Get("Cache-Control") == "no-store" {
							return nil
						}
						for _, season := range result.MediaContainer.Metadata {
							want := 40
							if season.RatingKey == core.SeasonKey(7331, 1).String() {
								want = 38
							}
							wantLeaves(t, season.RatingKey, season, want, 0)
						}
						if len(result.MediaContainer.Directory) != 1 {
							t.Fatalf("expected an All episodes entry, got %+v", result.MediaContainer.Directory)
						}
						wantLeaves(t, "All episodes", result.MediaContainer.Directory[0], seasonCount*40-2, 0)
					}
					if explicitLeaves {
						var result struct {
							MediaContainer struct{ Size int }
						}
						if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil || result.MediaContainer.Size != seasonCount*40 {
							t.Fatalf("%s: first response has %d episodes, decode error %v", route, result.MediaContainer.Size, err)
						}
					}
					return stats
				}
				path := "/library/metadata/" + show.Key.String() + suffix
				first := call(path)
				if seasonList {
					allowProvisionalCounts = false
					if first == nil {
						c.WaitRefreshes()
						_ = call(path)
					} else if got := p.foreground.Load(); got != 1+int64(seasonCount) {
						t.Fatalf("season list made %d foreground calls, want show details and %d season fills", got, seasonCount)
					}
					// The mirrored counts should require no more provider calls.
					before := p.foreground.Load()
					_ = call(path)
					if got := p.foreground.Load(); got != before {
						t.Fatalf("stored season list made %d foreground calls", got-before)
					}
					return
				}
				if !local || explicitLeaves {
					return
				}
				if p.foreground.Load() != 1 {
					t.Fatalf("cold show foreground=%d", p.foreground.Load())
				}
				// Join the admitted show publication before opening more pages.
				// The provider still holds background seasons throughout.
				if _, err := c.Get(core.WithColdDetail(t.Context(), show.Key), show.Key); err != nil {
					t.Fatal(err)
				}
				// Concurrent views reuse the same admitted show job/flight.
				var opened sync.WaitGroup
				for range 4 {
					opened.Add(1)
					go func() {
						defer opened.Done()
						stats := call(path)
						if stats.Writes() != 0 {
							t.Errorf("concurrent repeat: writes=%d", stats.Writes())
						}
					}()
				}
				opened.Wait()
				before := p.foreground.Load()
				repeat := call(path)
				if p.foreground.Load() != before || repeat.Writes() != 0 {
					t.Fatalf("repeat view: calls=%d writes=%d", p.foreground.Load()-before, repeat.Writes())
				}
				// Season 30 has priority while background seasons 1..6 are held.
				_ = call("/library/metadata/" + core.SeasonKey(7331, 30).String() + "/children")
				if p.foreground.Load() != before+1 {
					t.Fatalf("cold season foreground=%d", p.foreground.Load()-before)
				}
				before = p.foreground.Load()
				again := call("/library/metadata/" + core.SeasonKey(7331, 30).String() + "/children")
				if p.foreground.Load() != before || again.Writes() != 0 {
					t.Fatalf("stored season calls=%d writes=%d", p.foreground.Load()-before, again.Writes())
				}
				before = p.foreground.Load()
				_ = call("/library/metadata/" + core.EpisodeKey(7331, 29, 1).String())
				if p.foreground.Load() != before+1 {
					t.Fatalf("cold episode calls=%d", p.foreground.Load()-before)
				}
				before = p.foreground.Load()
				episode := call("/library/metadata/" + core.EpisodeKey(7331, 29, 1).String())
				if p.foreground.Load() != before || episode.Writes() != 0 {
					t.Fatalf("repeat episode calls=%d writes=%d", p.foreground.Load()-before, episode.Writes())
				}
				close(p.release)
				released = true
				c.WaitRefreshes()
				before = p.foreground.Load()
				finished := call("/library/metadata/" + core.SeasonKey(7331, 30).String() + "/children")
				if p.foreground.Load() != before || finished.Writes() != 0 {
					t.Fatalf("finished season fetched again: calls=%d writes=%d", p.foreground.Load()-before, finished.Writes())
				}
				if p.shows.Load() != 1 {
					t.Fatalf("show job fetched show %d times", p.shows.Load())
				}
				p.mu.Lock()
				defer p.mu.Unlock()
				for n, calls := range p.seasons {
					if calls != 1 {
						t.Errorf("season %d fetched %d times", n, calls)
					}
				}
				if len(p.seasons) != 30 {
					t.Errorf("background filled %d seasons", len(p.seasons))
				}
			})
		}
	}
}

// The request can time out with seasons still queued. The same fill must
// drain the queue so the next request can use every season's episode rows.
func TestColdShowChildrenTimeoutKeepsStartedFills(t *testing.T) {
	const seasonCount = 8
	p := &coldDetailProvider{
		release:     make(chan struct{}),
		started:     &atomic.Int64{},
		firstFill:   make(chan struct{}),
		seasons:     map[int]int{},
		seasonCount: seasonCount,
	}
	db := store.OpenTest(t)
	c, err := catalog.New(db, p, config.Catalog{}, nil, catalog.WithNow(func() time.Time { return fixedNow }))
	if err != nil {
		t.Fatal(err)
	}
	show := core.ShowKey(7331)
	// Publish the show and summaries before holding the season payloads.
	if _, err := c.Get(core.WithColdDetail(t.Context(), show), show); err != nil {
		t.Fatal(err)
	}
	f := newFixture(func(d *testServerDeps) {
		d.Catalog = c
		d.State = state.New(db, state.Options{})
		d.DB = db
		d.DisableEnrichment = true
		d.Recommender = nil
	})
	release := sync.OnceFunc(func() { close(p.release) })
	t.Cleanup(func() {
		release()
		c.WaitRefreshes()
		f.srv.Close()
	})
	call := func(ctx context.Context) *httptest.ResponseRecorder {
		r := httptest.NewRequestWithContext(ctx, http.MethodGet, "/library/metadata/"+show.String()+"/children", nil)
		r.Header.Set("X-Plex-Token", ownerToken)
		r.Header.Set("Accept", "application/json")
		w := httptest.NewRecorder()
		f.srv.ServeHTTP(w, r)
		return w
	}

	// Admit a fill before starting the request with a short provider wait.
	// Both requests share the job, whose provider calls are held until the
	// bounded request has returned its stored season summaries.
	opener := make(chan *httptest.ResponseRecorder, 1)
	go func() { opener <- call(t.Context()) }()
	var openingResponse *httptest.ResponseRecorder
	drained := false
	defer func() {
		release()
		if !drained {
			<-opener
		}
	}()
	select {
	case <-p.firstFill:
	case openingResponse = <-opener:
		drained = true
		t.Fatalf("opener returned %d before starting a fill: %s", openingResponse.Code, openingResponse.Body)
	}
	first := call(catalog.WithReadWaitBudget(t.Context(), time.Millisecond))

	if first.Code != http.StatusOK || first.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("slow season fill responded %d, want 200 no-store: %s", first.Code, first.Body)
	}
	var result struct{ MediaContainer pageContainer }
	if err := json.Unmarshal(first.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if got := len(result.MediaContainer.Metadata); got != seasonCount {
		t.Fatalf("first response listed %d seasons, want all %d stored summaries", got, seasonCount)
	}
	if got := p.started.Load(); got == 0 || got >= seasonCount {
		t.Fatalf("started %d of %d fills before the deadline, want some still queued", got, seasonCount)
	}

	release()
	openingResponse = <-opener
	drained = true
	if openingResponse.Code != http.StatusOK {
		t.Fatalf("opener responded %d: %s", openingResponse.Code, openingResponse.Body)
	}
	c.WaitRefreshes()
	if got := p.started.Load(); got != seasonCount {
		t.Fatalf("background filled %d of %d seasons before retry", got, seasonCount)
	}
	next := call(t.Context())
	if next.Code != http.StatusOK {
		t.Fatalf("retry responded %d: %s", next.Code, next.Body)
	}
	result.MediaContainer = pageContainer{}
	if err := json.Unmarshal(next.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if got := len(result.MediaContainer.Metadata); got != seasonCount {
		t.Fatalf("retry listed %d seasons, want %d", got, seasonCount)
	}
	for _, season := range result.MediaContainer.Metadata {
		wantLeaves(t, season.RatingKey, season, 40, 0)
	}
	if got := len(result.MediaContainer.Directory); got != 1 {
		t.Fatalf("retry listed %d directories, want All episodes", got)
	}
	wantLeaves(t, "All episodes", result.MediaContainer.Directory[0], seasonCount*40, 0)
	if got := p.started.Load(); got != seasonCount {
		t.Fatalf("retry started %d more season fills", got-seasonCount)
	}
}

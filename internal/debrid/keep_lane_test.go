package debrid

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/core"
)

// countingRD is the Real-Debrid fake with every request and every add
// counted.
func countingRD(t *testing.T) (srv *httptest.Server, requests, adds *atomic.Int64) {
	t.Helper()
	requests, adds = new(atomic.Int64), new(atomic.Int64)
	fake := (&fakeRD{cached: true}).handler(t)
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.URL.Path == "/torrents/addMagnet" {
			adds.Add(1)
		}
		fake.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv, requests, adds
}

func keepTestService(t *testing.T, url string) *Service {
	t.Helper()
	s := NewService(config.Debrid{CachedOnly: true, RemoveUncached: true, Providers: []config.DebridProvider{
		{ID: "rd", Kind: config.DebridRealDebrid, APIKey: testKey, Enabled: true},
	}}, Options{ProviderOptions: fastOpts(url)})
	if len(s.active()) != 1 || s.active()[0].api == nil {
		t.Fatal("the test account has no pacer")
	}
	// No add spacing: a yield here is the Play's presence, never the clock.
	s.active()[0].api.configureRDAdds(0, nil)
	return s
}

func keepRelease() core.Release {
	return core.Release{ID: "kept", Name: "Movie.2024.1080p.WEB-DL", Protocol: core.ProtocolTorrent, InfoHash: testHash}
}

// A keep-marked acquire on an account a Play is using sends nothing and
// answers with a wait the job can resume (ErrBudgetExhausted), not with a
// failure of the release. Once the Play is done the same acquire adds.
func TestKeepAddWaitingBehindPlaySendsNothing(t *testing.T) {
	srv, requests, adds := countingRD(t)
	s := keepTestService(t, srv.URL)
	keep := core.WithKeepAdd(core.WithIndexerPurpose(t.Context(), core.IndexerPurposeConsole))

	_, release, err := s.active()[0].api.reserve(core.WithExplicitPlay(t.Context()), true)
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.Acquire(keep, keepRelease())
	release()
	if !errors.Is(err, core.ErrBudgetExhausted) || errors.Is(err, core.ErrNotCached) || errors.Is(err, core.ErrNotAvailable) {
		t.Fatalf("keep add behind a Play: %v, want a wait (budget exhausted) and no verdict on the release", err)
	}
	if n := requests.Load(); n != 0 {
		t.Fatalf("keep add behind a Play sent %d requests, want none", n)
	}

	if _, err := s.Acquire(keep, keepRelease()); err != nil {
		t.Fatalf("keep add on an idle account: %v", err)
	}
	if adds.Load() != 1 {
		t.Fatalf("keep add on an idle account made %d adds, want 1", adds.Load())
	}
}

// The same keep add, once a Play joined it, is the Play: it does not yield.
func TestKeepAddJoinedByPlayDoesNotYield(t *testing.T) {
	srv, _, adds := countingRD(t)
	s := keepTestService(t, srv.URL)
	joined := core.WithExplicitPlay(core.WithKeepAdd(t.Context()))

	_, release, err := s.active()[0].api.reserve(core.WithExplicitPlay(t.Context()), true)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if _, err := s.Acquire(joined, keepRelease()); err != nil {
		t.Fatalf("a Play that joined a keep add: %v", err)
	}
	if adds.Load() != 1 {
		t.Fatalf("a Play that joined a keep add made %d adds, want 1", adds.Load())
	}
}

// Kept-background work reads only: on an idle account it still adds nothing.
func TestKeptBackgroundNeverAdds(t *testing.T) {
	srv, _, adds := countingRD(t)
	s := keepTestService(t, srv.URL)
	_, err := s.Acquire(core.WithKeptBackground(t.Context()), keepRelease())
	if err == nil {
		t.Fatal("kept-background work acquired a release")
	}
	if adds.Load() != 0 {
		t.Fatalf("kept-background work made %d adds", adds.Load())
	}
}

func TestYieldsToPlay(t *testing.T) {
	base := context.Background()
	for _, tc := range []struct {
		name string
		ctx  context.Context
		want bool
	}{
		{"play", core.WithExplicitPlay(base), false},
		{"console", core.WithIndexerPurpose(base, core.IndexerPurposeConsole), false},
		{"keep add", core.WithKeepAdd(base), true},
		{"keep add a Play joined", core.WithExplicitPlay(core.WithKeepAdd(base)), false},
		{"kept background", core.WithKeptBackground(base), true},
		{"background check", core.WithBackgroundBudget(base, nil), true},
	} {
		if got := yieldsToPlay(tc.ctx); got != tc.want {
			t.Errorf("%s: yieldsToPlay %v, want %v", tc.name, got, tc.want)
		}
		if tc.name == "keep add" && lowPriority(tc.ctx) {
			t.Error("a keep add must keep its add permission (not low priority)")
		}
	}
}

func TestKeptBackgroundLiveNext(t *testing.T) {
	srv, _, adds := countingRD(t)
	s := keepTestService(t, srv.URL)
	ctx := core.WithNextEpisodePreparation(core.WithKeptBackground(t.Context()), 1, func() bool { return true })
	if ok, _, asked := trialAdd(ctx); ok || asked {
		t.Error("live exception reached for kept background")
	}
	if _, err := s.Acquire(ctx, keepRelease()); err == nil || adds.Load() != 0 {
		t.Errorf("kept background added: %v", err)
	}
}

func TestKeepListYieldIsPrivate(t *testing.T) {
	for _, kind := range []string{"shared", "rd"} {
		t.Run(kind, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var c listCache
				var rd rdLists
				gate := make(chan struct{})
				playDone := false
				reuseDone := false
				load := func(ctx context.Context) (map[string]string, error) {
					if core.KeepAdd(ctx) {
						<-gate
						// A transport can still finish after cancellation.
						return map[string]string{"hash": "obsolete"}, nil
					}
					return map[string]string{"hash": "item"}, nil
				}
				find := func(ctx context.Context) (string, error) {
					if kind == "shared" {
						return c.find(ctx, time.Now(), "hash", load)
					}
					recent := func(ctx context.Context) (rdList, error) {
						m, err := load(ctx)
						return rdList{byHash: m}, err
					}
					return rd.find(ctx, time.Now, "hash", recent, recent)
				}
				go func() {
					if _, err := find(core.WithKeepAdd(t.Context())); !errors.Is(err, core.ErrBudgetExhausted) {
						t.Errorf("keep: %v", err)
					}
				}()
				synctest.Wait()
				if kind == "shared" {
					go func() {
						if _, err := c.reuse(core.WithExplicitPlay(t.Context()), time.Now(), "hash"); err != nil {
							t.Error(err)
						}
						reuseDone = true
					}()
					synctest.Wait()
					if !reuseDone {
						t.Error("reuse waited for the keep")
					}
				}
				go func() {
					defer func() { playDone = true }()
					if got, err := find(core.WithExplicitPlay(t.Context())); err != nil || got != "item" {
						t.Errorf("Play got %q, %v", got, err)
					}
				}()
				synctest.Wait()
				if !playDone {
					t.Error("Play waited for the keep")
				}
				close(gate)
				synctest.Wait()
				if got, err := find(core.WithExplicitPlay(t.Context())); err != nil || got != "item" {
					t.Errorf("late keep result replaced Play: %q, %v", got, err)
				}
			})
		})
	}
}

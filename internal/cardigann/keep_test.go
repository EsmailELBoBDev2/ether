package cardigann

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/newznab"
)

func TestKeepSharesLogin(t *testing.T) {
	for _, mode := range []string{"cold", "expired", "stored", "Keep fails", "Play fails"} {
		t.Run(mode, func(t *testing.T) {
			site := newPrivateSite(t)
			var attempts atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/takelogin.php" {
					attempts.Add(1)
				}
				site.serve(w, r)
			}))
			defer srv.Close()
			now := testNow
			sessions := &sessionStore{now: func() time.Time { return now }}
			fresh := func() *Runner {
				r := testRunner(t, loadDef(t, "private.yml"), srv.URL, runnerSetup{settings: aliceSettings, sessions: sessions})
				r.now = func() time.Time { return now }
				return r
			}
			r := fresh()
			keep, play := core.WithKeptBackground(t.Context()), core.WithExplicitPlay(t.Context())
			search := func(ctx context.Context, fail bool) {
				t.Helper()
				ctx, coverage := core.WithSearchCoverage(ctx)
				rows, err := r.Search(ctx, core.SearchRequest{Type: core.TypeMovie, Title: "Private Film", Year: 2020}, nil, nil, nil)
				if fail {
					if len(rows) != 0 || core.KeepWork(ctx) && (err != nil || coverage.Incomplete()) || !core.KeepWork(ctx) && !errors.Is(err, ErrLogin) {
						t.Fatalf("failure: rows=%d err=%v gap=%t", len(rows), err, coverage.Incomplete())
					}
				} else if err != nil || coverage.Incomplete() || len(rows) != 1 || rows[0].Name != "Private.Film.2020.1080p" {
					t.Fatalf("search: rows=%d err=%v gap=%t", len(rows), err, coverage.Incomplete())
				}
			}
			switch mode {
			case "stored":
				search(play, false)
				r = fresh()
			case "expired":
				r.setLoggedIn(true)
			case "Keep fails", "Play fails":
				r.settings = map[string]string{"username": "alice", "password": "wrong"}
				first := keep
				if mode == "Play fails" {
					first = play
				}
				search(first, true)
				if r.loginFailedAt.IsZero() || attempts.Load() != 1 {
					t.Fatal("missing cooldown")
				}
				r.settings = aliceSettings
				now = now.Add(loginFailureCooldown - time.Second)
				search(keep, true)
				search(play, true)
				if attempts.Load() != 1 {
					t.Fatal("retried before Play cooldown expired")
				}
				now = now.Add(time.Second)
			}
			search(keep, false)
			search(play, false)
			search(keep, false)
			if site.loginCount() != 1 {
				t.Fatalf("logins=%d", site.loginCount())
			}
		})
	}
}

func TestKeepRequestDelay(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := core.WithKeptBackground(t.Context())
		s := &httpSession{delay: time.Minute}
		cancelled, cancel := context.WithCancel(ctx)
		cancel()
		if _, err := s.pace(cancelled); !errors.Is(err, context.Canceled) || !s.last.IsZero() {
			t.Errorf("cancelled Keep took a departure: %v, %v", err, s.last)
		}
		_, err := s.acquireHost(ctx, "https://fakepublic.invalid/", func() error { return core.ErrBudgetExhausted })
		if !errors.Is(err, core.ErrBudgetExhausted) || !s.last.IsZero() {
			t.Fatal("budget refusal took a departure", err, s.last)
		}
		s.last = time.Now()
		last := s.last
		if _, err := s.pace(ctx); !errors.Is(err, core.ErrIndexerHostBusy) || !s.last.Equal(last) {
			t.Errorf("Keep reserved a future departure: %v, %v", err, s.last)
		}
		// Play can still take the next departure while Keep waits.
		waiting, stop := context.WithCancel(ctx)
		done := make(chan error, 1)
		go func() {
			_, err := s.acquireHost(waiting, "https://fakepublic.invalid/", nil)
			done <- err
		}()
		synctest.Wait()
		if _, err := s.pace(core.WithExplicitPlay(ctx)); err != nil || time.Since(last) != s.delay {
			t.Fatal("Play queued behind Keep", err)
		}
		stop()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Fatal("Keep cancelled while waiting", err)
		}
		time.Sleep(s.delay)
		if _, err := s.pace(ctx); err != nil {
			t.Fatal(err)
		}
		sent := time.Now()
		if _, err := s.pace(core.WithExplicitPlay(ctx)); err != nil || time.Since(sent) != s.delay {
			t.Fatal("departure spacing", err, time.Since(sent))
		}
	})
}

func TestKeepYieldsToActiveSearch(t *testing.T) {
	def := loadDef(t, "public.yml")
	def.RequestDelay = 30
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(publicPage)) }))
	defer site.Close()
	r := testRunner(t, def, site.URL, runnerSetup{})
	q := core.SearchRequest{Type: core.TypeMovie, Title: "The Signal", Year: 1999}
	checked := false
	_, _ = r.Search(core.WithExplicitPlay(t.Context()), q, nil, nil, func(context.Context, string) error {
		checked = true
		ctx, coverage := core.WithSearchCoverage(core.WithKeptBackground(t.Context()))
		_, err := r.Search(ctx, q, nil, nil, func(context.Context, string) error {
			t.Error("Keep reserved a hit while Play was active")
			return nil
		})
		if !errors.Is(err, core.ErrIndexerHostBusy) || !coverage.Incomplete() || !r.http.last.IsZero() {
			t.Errorf("Keep during Play: err=%v incomplete=%v last=%v", err, coverage.Incomplete(), r.http.last)
		}
		return core.ErrIndexerHostBusy
	})
	if !checked {
		t.Fatal("Play did not reach the site")
	}
}

type keepTransport func(*http.Request) (*http.Response, error)

func (f keepTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestKeepDelayedSeasonFallback(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		def := loadDef(t, "public.yml")
		def.RequestDelay = 5
		def.Search.KeywordsFilters = nil
		r := testRunner(t, def, "https://fakepublic.invalid/", runnerSetup{})
		var primary time.Time
		r.http.client.Transport = keepTransport(func(req *http.Request) (*http.Response, error) {
			w := httptest.NewRecorder()
			switch req.URL.Query().Get("search") {
			case "Signal S01E02":
				primary = time.Now()
				w.WriteString(`<table id="torrents"><tbody></tbody></table>`)
			case "Signal S01":
				if primary.IsZero() || time.Since(primary) < r.http.delay {
					t.Error("fallback missed the primary or its site delay")
				}
				w.WriteString(`<table id="torrents"><tbody><tr><td><a href="?cat=2">TV</a></td><td><a class="title" href="/d/1">Signal.S01.COMPLETE.1080p</a><a href="magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567">dl</a></td><td class="size">8 GB</td><td class="seeders">9</td><td class="leechers">1</td></tr></tbody></table>`)
			default:
				t.Errorf("unexpected query %s", req.URL)
			}
			return w.Result(), nil
		})
		ctx, coverage := core.WithSearchCoverage(core.WithKeptBackground(t.Context()))
		var b budget
		rows, err := r.Search(ctx, core.SearchRequest{Type: core.TypeEpisode, Title: "Signal", Season: 1, Episode: 2}, nil, nil, b.reserve)
		if b.hits != 2 {
			t.Fatalf("charged %d hits for two requests", b.hits)
		}
		if err != nil || coverage.Incomplete() || len(rows) != 1 || !strings.Contains(rows[0].Name, "S01.COMPLETE") {
			t.Fatalf("fallback got %v, %v", rows, err)
		}
	})
}

func TestKeepUnsentFallbackBudget(t *testing.T) {
	for _, tc := range []struct {
		name string
		want error
	}{{"cancel", context.Canceled}, {"active Play", core.ErrIndexerHostBusy}} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				def := loadDef(t, "public.yml")
				def.RequestDelay = 5
				def.Search.KeywordsFilters = nil
				r := testRunner(t, def, "https://fakepublic.invalid/", runnerSetup{})
				sent := 0
				r.http.client.Transport = keepTransport(func(*http.Request) (*http.Response, error) {
					sent++
					w := httptest.NewRecorder()
					w.WriteString(`<table id="torrents"><tbody></tbody></table>`)
					return w.Result(), nil
				})
				q := core.SearchRequest{Type: core.TypeEpisode, Title: "Signal", Season: 1, Episode: 2}
				ctx, cancel := context.WithCancel(core.WithKeptBackground(t.Context()))
				defer cancel()
				var b budget
				done := make(chan error, 1)
				go func() {
					_, err := r.Search(ctx, q, nil, nil, b.reserve)
					done <- err
				}()
				synctest.Wait() // Empty primary sent, fallback waiting for the site delay.
				if tc.want == context.Canceled {
					cancel()
				} else {
					_, _ = r.Search(core.WithExplicitPlay(t.Context()), q, nil, nil, func(context.Context, string) error {
						time.Sleep(r.http.delay)
						synctest.Wait()
						return core.ErrIndexerHostBusy
					})
				}
				if err := <-done; !errors.Is(err, tc.want) || sent != 1 || b.hits != 1 {
					t.Fatalf("sent %d, charged %d, err %v", sent, b.hits, err)
				}
			})
		})
	}
}
func TestRefusedKeepChargeDoesNotDelayPlay(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		keep := core.WithKeptBackground(t.Context())
		s := &httpSession{delay: time.Minute} // maxRequestDelay
		charging, refuse := make(chan struct{}), make(chan struct{})
		keepDone := make(chan error, 1)
		go func() {
			_, err := s.acquireHost(keep, "https://fakepublic.invalid/", func() error {
				close(charging)
				<-refuse // budget I/O in progress
				return core.ErrBudgetExhausted
			})
			keepDone <- err
		}()
		<-charging
		start := time.Now()
		playDone := make(chan time.Duration, 1)
		go func() {
			_, _ = s.pace(core.WithExplicitPlay(t.Context()))
			playDone <- time.Since(start)
		}()
		synctest.Wait() // Play is now inside pace
		close(refuse)
		if err := <-keepDone; err == nil {
			t.Fatal("charge was meant to be refused")
		}
		waited := <-playDone
		if waited != 0 {
			t.Fatalf("Play was delayed %v by a Keep departure that was refused", waited)
		}
	})
}

func TestKeepSolveAdmission(t *testing.T) {
	for _, playFirst := range []bool{false, true} {
		t.Run(map[bool]string{false: "Keep", true: "Play"}[playFirst], func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				keep, play := core.WithKeptBackground(t.Context()), core.WithExplicitPlay(t.Context())
				first := keep
				if playFirst {
					first = play
				}
				block := make(chan struct{})
				solver := func(ctx context.Context, site string) error {
					s := testRunner(t, loadDef(t, "cf.yml"), site, runnerSetup{}).http
					s.flareHC = &http.Client{Transport: keepTransport(func(*http.Request) (*http.Response, error) {
						if site == "https://one.invalid" {
							<-block
						}
						w := httptest.NewRecorder()
						w.WriteString(`{"status":"ok","solution":{"status":200}}`)
						return w.Result(), nil
					})}
					_, err := s.solve(ctx, "https://solver.invalid", site)
					return err
				}
				done := make(chan error, 1)
				go func() { done <- solver(first, "https://one.invalid") }()
				synctest.Wait()
				if err := solver(keep, "https://two.invalid"); !errors.Is(err, core.ErrIndexerHostBusy) {
					t.Errorf("second solve: %v", err)
				}
				if err := solver(play, "https://three.invalid"); err != nil {
					t.Error(err)
				}
				close(block)
				if err := <-done; err != nil {
					t.Fatal(err)
				}
				if err := solver(keep, "https://two.invalid"); err != nil {
					t.Fatal(err)
				}
			})
		})
	}
}

func TestKeepSiteDeparture(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		keep := core.WithKeptBackground(t.Context())
		const target = "https://site.invalid/"
		for _, delay := range []time.Duration{0, time.Minute} {
			s := &httpSession{delay: delay, hosts: newznab.NewHostLimiter(2), site: "first"}
			charged := false
			release, err := s.acquireHost(keep, target, func() error {
				charged = true
				free, err := s.hosts.Acquire(keep, target, "other")
				if err != nil {
					t.Errorf("host held during reservation: %v", err)
				} else {
					free()
				}
				s.last = time.Now()
				if delay == 0 {
					s.playing++
				}
				return nil
			})
			if release != nil {
				release()
			}
			if !charged || !errors.Is(err, core.ErrIndexerHostBusy) {
				t.Errorf("delay %v, charged %t, departure after Play overtook Keep: %v", delay, charged, err)
			}
		}
	})
}

package usenet

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
)

// A check that nobody answers gives all but one of its connections back once another one
// waits for them, and asks everything again when the answers come.
func TestSilentCheckLeavesConnectionsToOthers(t *testing.T) {
	testSilentChecks(t, false)
}

func TestSilentCheckInheritsReleasedConnections(t *testing.T) {
	testSilentChecks(t, true)
}

func testSilentChecks(t *testing.T, stagger bool) {
	synctest.Test(t, func(t *testing.T) {
		p := stallTestProvider("a", false)
		p.Connections = 10
		f, _ := newSilentArticles(t, p)
		var slow []string
		for i := range 200 {
			slow = append(slow, fmt.Sprintf("slow%d@x", i))
		}
		ctx, cancel := context.WithCancel(t.Context())
		var wg sync.WaitGroup
		for i := range 2 {
			wg.Go(func() { _ = f.StatStream(ctx, slow, func(string, bool) bool { return true }) })
			if stagger && i == 0 {
				// The first check holds every STAT slot. Its silence
				// expires just before the queued check's timer.
				synctest.Wait()
				time.Sleep(time.Millisecond)
			}
		}
		synctest.Wait()
		asked := time.Now()
		n := 0
		if err := f.StatStream(t.Context(), []string{"good1@x", "good2@x"}, func(string, bool) bool { n++; return true }); err != nil || n != 2 {
			t.Fatalf("the check of the good copy: %d answers, %v", n, err)
		}
		if took := time.Since(asked); took > statSilence+5*statSilenceCheck {
			t.Fatalf("it waited %s for a connection", took)
		}
		cancel()
		wg.Wait()
	})
}

// A wait behind ordinary work is not evidence of silence. The first STAT
// still gets a full second, even with a third check waiting for a slot.
func TestSlowAnswersAfterWaitingForConnections(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := stallTestProvider("a", false)
		p.Connections = 10
		f, s := newSilentArticles(t, p)
		pools, _ := f.providerSet()
		pool := pools[0]
		var held []*Conn
		var ids []string
		for i := range 9 {
			c, err := pool.get(t.Context(), core.PriorityReadahead)
			if err != nil {
				t.Fatal(err)
			}
			held = append(held, c)
			ids = append(ids, fmt.Sprintf("late%d@x", i))
		}
		var wg sync.WaitGroup
		check := func(ids []string) {
			n := 0
			if err := f.StatStream(t.Context(), ids, func(_ string, ok bool) bool {
				if ok {
					n++
				}
				return true
			}); err != nil || n != len(ids) {
				t.Errorf("%d of %d answers, %v", n, len(ids), err)
			}
		}
		wg.Go(func() { check(ids) })
		synctest.Wait()
		time.Sleep(500 * time.Millisecond)
		for _, c := range held {
			pool.put(c, core.PriorityReadahead)
		}
		synctest.Wait()
		check([]string{"good@x"})
		wg.Wait()
		if n := s.dials.Load(); n != 9 {
			t.Fatalf("slow answers lost connections: %d dials, want 9", n)
		}
	})
}

// A provider that takes long over each question is not silent: its check keeps its
// connections, also while others wait for one.
func TestSlowAnswersKeepTheirConnections(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := stallTestProvider("a", false)
		p.Connections = 10
		f, s := newSilentArticles(t, p)
		var wg sync.WaitGroup
		for n := range 3 {
			var ids []string
			for i := range 100 {
				ids = append(ids, fmt.Sprintf("late%d.%d@x", n, i))
			}
			wg.Go(func() {
				got := 0
				if err := f.StatStream(t.Context(), ids, func(string, bool) bool { got++; return true }); err != nil || got != len(ids) {
					t.Errorf("%d answers, %v", got, err)
				}
			})
		}
		wg.Wait()
		time.Sleep(10 * time.Second) // what was asked twice ends
		if n := s.dials.Load(); n > 20 {
			t.Fatalf("%d connections opened, want about the 10 of the account", n)
		}
	})
}

// The provider counts a closed socket against the account for a while.
// A fifth, healthy copy must be checked and readable on the first press.
func TestPlayWithFourSilentCopiesAndDelayedTeardown(t *testing.T) {
	for _, tc := range []struct {
		name          string
		slots, silent int
		linger        time.Duration
	}{
		{"0s", 10, 4, 0},
		{"18s", 10, 4, 18 * time.Second},
		{"four_slots", 4, 5, 18 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := stallTestProvider("a", false)
				p.Connections = tc.slots
				f, s := newSilentArticles(t, p)
				s.cap, s.linger = int32(p.Connections), tc.linger
				ctx, cancel := context.WithCancel(core.WithSourceProgress(core.WithExplicitPlay(t.Context()), &core.SourceProgress{Checks: 5}))
				defer cancel()
				pressed := time.Now()
				var wg sync.WaitGroup
				for i := range tc.silent {
					if i == 1 {
						time.Sleep(1200 * time.Millisecond)
					}
					var ids []string
					for j := range 200 {
						ids = append(ids, fmt.Sprintf("slow%d.%d@x", i, j))
					}
					wg.Go(func() {
						_ = f.StatStream(ctx, ids, func(string, bool) bool { t.Error("silent copy received a verdict"); return true })
					})
					synctest.Wait()
				}
				good, stop := context.WithTimeout(ctx, 5*time.Second)
				defer stop()
				n := 0
				err := f.StatStream(good, []string{"good1@x", "good2@x"}, func(_ string, ok bool) bool {
					if ok {
						n++
					}
					return true
				})
				cancel()
				wg.Wait()
				if tc.slots < tc.silent && n == 0 && good.Err() == context.DeadlineExceeded && errors.Is(err, context.DeadlineExceeded) {
					// Five silent copies cannot fit in four slots. No slot
					// means no verdict about the following copy.
					t.Logf("still waiting after %v with %d dials", time.Since(pressed), s.dials.Load())
					return
				}
				if err != nil || n != 2 {
					t.Fatalf("good copy after %v: %d answers, %v (%d dials)", time.Since(pressed), n, err, s.dials.Load())
				}
				data, err := f.Body(t.Context(), "good1@x", nil, core.PriorityLive)
				t.Logf("first body after %v with %d dials", time.Since(pressed), s.dials.Load())
				if took := time.Since(pressed); err != nil || string(data) != "movie" || took > 2500*time.Millisecond || s.dials.Load() > int32(p.Connections-1) {
					t.Fatalf("first picture after %v: %q, %v (%d dials)", took, data, err, s.dials.Load())
				}
			})
		})
	}
}

func TestPlayCheckSharesOnlyUntilAnswered(t *testing.T) {
	for _, slots := range []int{1, 3, 10} {
		for _, viewers := range []int{1, 2} {
			for _, width := range []int{0, 5} {
				t.Run(fmt.Sprintf("%d slots/%d viewers/window %d", slots, viewers, width), func(t *testing.T) {
					synctest.Test(t, func(t *testing.T) {
						p := stallTestProvider("a", false)
						p.Connections = slots
						f, s := newSilentArticles(t, p)
						var wg sync.WaitGroup
						started := time.Now()
						for v := range viewers {
							wg.Go(func() {
								ctx := core.WithSourceProgress(t.Context(), &core.SourceProgress{Checks: width})
								var ids []string
								for j := range 100 {
									ids = append(ids, fmt.Sprintf("good%d.%d@x", v, j))
								}
								n := 0
								if err := f.StatStream(ctx, ids, func(_ string, ok bool) bool {
									if ok {
										n++
									}
									return true
								}); err != nil || n != len(ids) {
									t.Errorf("viewer %d: %d answers, %v", v, n, err)
								}
							})
						}
						wg.Wait()
						if took := time.Since(started); took != 0 || s.dials.Load() > int32(slots) {
							t.Fatalf("%v, %d dials", took, s.dials.Load())
						}
					})
				})
			}
		}
	}
}

// No place yet is no verdict. A check queued behind other viewers must use
// their released connection as soon as it can, without a single extra login.
func TestPlayCheckWaitsForSmallAccount(t *testing.T) {
	for _, slots := range []int{1, 3} {
		t.Run(fmt.Sprint(slots), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := stallTestProvider("a", false)
				p.Connections = slots
				f, s := newSilentArticles(t, p)
				pools, _ := f.providerSet()
				pool := pools[0]
				var busy []*Conn
				for range slots {
					c, err := pool.get(t.Context(), core.PriorityLive)
					if err != nil {
						t.Fatal(err)
					}
					busy = append(busy, c)
				}
				var asked, answered bool
				ctx := core.WithSourceProgress(t.Context(), &core.SourceProgress{Checks: 5, Asked: func() { asked = true }})
				done := make(chan error, 1)
				go func() {
					done <- f.StatStream(ctx, []string{"good@x"}, func(_ string, present bool) bool {
						answered = true
						if !present {
							t.Error("missing")
						}
						return true
					})
				}()
				time.Sleep(time.Second)
				synctest.Wait()
				if asked || answered || len(done) != 0 {
					t.Fatal("no slot, but the copy was asked or decided")
				}
				free := time.Now()
				for _, c := range busy {
					pool.put(c, core.PriorityLive)
				}
				if err := <-done; err != nil || !asked || !answered || time.Since(free) != 0 || s.dials.Load() != int32(slots) {
					t.Fatalf("asked %t, answered %t after %v, %d logins, %v", asked, answered, time.Since(free), s.dials.Load(), err)
				}
			})
		})
	}
}

package stream

import (
	"context"
	"fmt"
	"net"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/usenet"
	"github.com/braedonsaunders/ether/internal/usenet/nntptest"
)

// TestHealthyCheckTable measures a 17-part film with five ranked copies.
// One check models a healthy lead. Five simultaneous checks also exercise
// cancellation. The first four KiB come through the opened media source.
func TestHealthyCheckTable(t *testing.T) {
	for _, slots := range []int{4, 10, 30, 50} {
		for _, accounts := range []int{1, 2} {
			for _, warm := range []bool{true, false} {
				for _, busy := range []bool{false, true} {
					for _, copies := range []int{1, 5} {
						key := fmt.Sprintf("%d/%d/warm=%t/busy=%t/copies=%d", slots, accounts, warm, busy, copies)
						t.Run(key, func(t *testing.T) {
							synctest.Test(t, func(t *testing.T) {
								measureHealthyCheck(t, slots, accounts, copies, warm, busy)
							})
						})
					}
				}
			}
		}
	}
}

func measureHealthyCheck(t *testing.T, slots, accounts, copies int, warm, busy bool) {
	const rtt = 60 * time.Millisecond
	var servers []*nntptest.Server
	var providers []config.UsenetProvider
	var films []*nntptest.Posting
	for i := range accounts {
		srv := nntptest.Start(t, nntptest.Options{Pipe: true, Username: "user", Password: "pass", MaxConns: slots})
		servers = append(servers, srv)
		providers = append(providers, srv.Provider(fmt.Sprint(i), slots))
		for j := range copies + 1 {
			film, err := srv.Post(map[string][]byte{fmt.Sprintf("film%d.mkv", j): mkvBytes(uint64(j+1), 170000)}, 10000, nntptest.PostOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if i == 0 {
				films = append(films, film)
			}
		}
	}
	dial := nntptest.Dialer(servers...)
	// During setup let all logins finish before the first STAT reply.
	warming := warm
	f := usenet.New(providers, usenet.Options{MinIdle: -1, KeepAlive: -1, Retries: -1, DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
		if !warming {
			time.Sleep(3 * rtt)
		}
		return dial(ctx, network, addr)
	}})
	defer f.Close()
	other := films[copies].Files[0].Segments[0].MessageID
	if warm {
		for _, srv := range servers {
			srv.SetFault(func(cmd, arg string) nntptest.Fault {
				if cmd == "STAT" {
					return nntptest.Fault{Delay: rtt}
				}
				return nntptest.Fault{}
			})
		}
		var wg sync.WaitGroup
		for i := range slots * accounts {
			if i > 0 && accounts > 1 {
				// Let routing see each slot already taken.
				synctest.Wait()
			}
			wg.Go(func() {
				if ok, err := f.Stat(t.Context(), other); !ok || err != nil {
					t.Errorf("warm %v %v", ok, err)
				}
			})
		}
		wg.Wait()
		for _, srv := range servers {
			if n := srv.Stats().Serving; n != slots {
				t.Fatalf("warm %d want %d", n, slots)
			}
		}
		warming = false
	}
	reading := make(chan struct{})
	started := sync.OnceFunc(func() { close(reading) })
	for _, srv := range servers {
		srv.SetLatency(rtt)
		srv.SetFault(func(cmd, arg string) nntptest.Fault {
			if cmd == "BODY" && (arg == other || arg == "<"+other+">") {
				started()
			}
			return nntptest.Fault{}
		})
	}
	var reader sync.WaitGroup
	var longest time.Duration
	if busy {
		reader.Go(func() {
			for i, seg := range films[copies].Files[0].Segments {
				start := time.Now()
				if b, err := f.Body(t.Context(), seg.MessageID, nil, core.PriorityLive); err != nil || len(b) == 0 {
					t.Errorf("live read %d: %v", i, err)
					return
				}
				if i > 0 {
					longest = max(longest, time.Since(start))
				}
			}
		})
		select {
		case <-reading:
		case <-time.After(time.Second):
			t.Fatal("no reader")
		}
	}
	e := New(f, nil, Options{HealthSamples: 12}, nil)
	defer e.Close()
	pressed := time.Now()
	type result struct {
		check time.Duration
		index int
	}
	done := make(chan result, copies)
	ctx, cancel := context.WithCancel(core.WithExplicitPlay(t.Context()))
	defer cancel()
	var group sync.WaitGroup
	for i := range copies {
		group.Go(func() {
			c := core.WithSourceProgress(ctx, &core.SourceProgress{Checks: 5})
			ok, err := e.CheckRelease(c, fmt.Sprint(i), films[i].NZB)
			if err == nil && ok {
				done <- result{time.Since(pressed), i}
			} else if ctx.Err() == nil {
				t.Errorf("check %v %v", ok, err)
				done <- result{}
			}
		})
	}
	winner := <-done
	cancel()
	trace := e.HealthTimings()
	// The first answer should leave work for the idle connections.
	// A single check issues 14 STATs. At four slots each worker
	// pulls at most one pipeline. Ten warm slots need two questions
	// per worker at most. With 30 or more there is one per worker.
	if copies == 1 {
		limit := 1
		switch {
		case slots == 4:
			limit = 4
		case slots == 10 && warm:
			limit = 2
		case slots == 10:
			limit = 5
		}
		if trace.StatDepth < 1 || trace.StatDepth > limit {
			t.Errorf("STAT batch %d, want 1..%d", trace.StatDepth, limit)
		}
	}
	m, err := e.Open(t.Context(), fmt.Sprint(winner.index), films[winner.index].NZB)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	var b [4096]byte
	if n, err := m.ReadAt(b[:], 0); n != len(b) || err != nil || b[0] != 0x1a {
		t.Fatalf("read %d %v", n, err)
	}
	first := time.Since(pressed)
	group.Wait()
	reader.Wait()
	t.Logf("STAT batch %d on %d connections, check %v, first %v, longest following read %v", trace.StatDepth, trace.StatConns, winner.check, first, longest)
}

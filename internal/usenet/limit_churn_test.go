package usenet

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/usenet/nntptest"
)

// A provider that comes to allow fewer connections than configured (another
// client took some of the account's connections) is learned within a few
// refusal rounds even while sockets keep closing: a seek drops a socket about
// every round, so there is nearly always a closed socket the server might
// still be counting. Until it is learned, refused handshakes are paced: no
// hammering.
//
// Runs in a synctest bubble on in-memory servers: every interval passes on
// the fake clock.
func TestLowerLimitLearnedUnderSocketChurn(t *testing.T) {
	synctest.Test(t, testLowerLimitLearnedUnderSocketChurn)
}

func testLowerLimitLearnedUnderSocketChurn(t *testing.T) {
	const (
		size    = 8
		limit   = 5
		readers = 12
		latency = 15 * time.Millisecond
		ids     = 32
		// A seek's article takes longer than abandonedBodyStatusWait to
		// answer, so the canceled request drops its socket.
		seekDelay = abandonedBodyStatusWait + 100*time.Millisecond
		// A streak of refusals is teardownRounds rounds excused, at
		// pauses of 0.5, 1, 2 and 4 s plus jitter, then a limit. Right
		// after the server lowers its limit the pool still holds more
		// sockets than it now allows, so the first caps it learns can lie
		// between 5 and 8: up to three streaks. A round refuses about the
		// dials beyond the limit, so the refused handshakes are bounded
		// by that many per round.
		maxLearn   = 40 * time.Second
		maxRefused = 3 * (teardownRounds + 1) * (size - limit)
	)
	s := nntptest.Start(t, nntptest.Options{Pipe: true, MaxConns: size, Latency: latency})
	for n := range ids {
		addSeg(t, s, fmt.Sprintf("a%d@x", n), []byte(fmt.Sprintf("article %d", n)))
	}
	for n := range 4 {
		addSeg(t, s, fmt.Sprintf("s%d@x", n), []byte(fmt.Sprintf("seek %d", n)))
	}
	prov := s.Provider("p", size)
	f := newFetcher(t, []config.UsenetProvider{prov}, Options{
		DialContext: nntptest.Dialer(s),
		limits:      limitTiming{widen: time.Hour},
	})
	var (
		mu      sync.Mutex
		lowered bool
		start   time.Time     // when the server lowered its limit
		before  int           // handshakes the server had refused by then
		learned time.Duration // fake time from start until the limit was learned
		refused int           // handshakes the server refused in that time
		done    = make(chan struct{})
	)
	var started sync.Map // seek article id -> chan struct{}
	s.SetFault(func(cmd, arg string) nntptest.Fault {
		mu.Lock()
		if lowered && learned == 0 {
			// The cap is what the server carried at the refusal judged a
			// limit: a socket that just closed can leave it one or two
			// below, which widening restores.
			if st := statsFor(f, prov.ID); st.MaxConnections <= limit {
				learned, refused = time.Since(start), s.Stats().Rejected-before
				close(done)
			}
		}
		mu.Unlock()
		if cmd != "BODY" || !strings.HasPrefix(arg, "s") {
			return nntptest.Fault{}
		}
		if ch, ok := started.LoadAndDelete(arg); ok {
			close(ch.(chan struct{}))
		}
		return nntptest.Fault{Delay: seekDelay}
	})

	ctx, cancel := context.WithCancel(t.Context())
	var wg sync.WaitGroup
	var next atomic.Int64
	for range readers {
		wg.Go(func() {
			for ctx.Err() == nil {
				_, _ = f.Body(ctx, fmt.Sprintf("a%d@x", next.Add(1)%ids), nil, core.PriorityLive)
			}
		})
	}
	// One seek at a time: each is canceled once the server starts
	// answering, so its socket is dropped mid-article.
	wg.Go(func() {
		for n := 0; ctx.Err() == nil; n++ {
			id := fmt.Sprintf("s%d@x", n%4)
			ch := make(chan struct{})
			started.Store(id, ch)
			sctx, scancel := context.WithCancel(ctx)
			fetched := make(chan struct{})
			go func() {
				defer close(fetched)
				_, _ = f.Body(sctx, id, nil, core.PriorityPrefetch)
			}()
			select {
			case <-ch:
			case <-fetched:
			case <-ctx.Done():
			}
			scancel()
			<-fetched
			started.Delete(id)
		}
	})

	// Run at the configured size with sockets closing, then take three of
	// the account's connections away.
	time.Sleep(5 * time.Second)
	if st := statsFor(f, prov.ID); st.MaxConnections != size || st.LimitRefusals != 0 {
		t.Fatalf("before the server lowered its limit: %+v", st)
	}
	mu.Lock()
	s.SetMaxConns(limit)
	lowered, start, before = true, time.Now(), s.Stats().Rejected
	mu.Unlock()
	select {
	case <-done:
	case <-time.After(time.Minute):
	}
	cancel()
	wg.Wait()

	st := statsFor(f, prov.ID)
	mu.Lock()
	defer mu.Unlock()
	t.Logf("learned after %v: %d handshakes refused, %d refusals retried as teardown, %d as a limit",
		learned, refused, st.TeardownRefusals, st.LimitRefusals)
	if learned == 0 {
		t.Fatalf("limit %d not learned within a minute on a pool of %d: %+v", limit, size, st)
	}
	if st.MaxConnections > limit || st.LimitRefusals == 0 {
		t.Fatalf("max connections %d, server allows %d: %+v", st.MaxConnections, limit, st)
	}
	if learned > maxLearn || refused > maxRefused {
		t.Fatalf("learned after %v with %d handshakes refused; want within %v and %d", learned, refused, maxLearn, maxRefused)
	}
}

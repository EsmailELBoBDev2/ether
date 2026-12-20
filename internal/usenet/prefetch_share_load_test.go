package usenet

import (
	"bytes"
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

// Under sustained viewer and background load, with seeks canceling
// background requests mid-article, changing usenet.prefetchSharePercent live
// never opens more sockets than a provider's connection limit (counted by
// the servers themselves, which refuse any connection over it), background
// prefetch holds no more than the new share once the slots it already held
// are released, a raised share admits more background work, and viewers'
// reads keep being served with the right bytes.
//
// A canceled request drops its socket while the server may still count it,
// so a redial can be refused. The server here lets go of a dropped socket as
// real NNTP servers do, as soon as it sees the client's close (within a round
// trip), so every such refusal must be retried as server teardown and no
// lower connection limit is ever learned.
//
// The servers are in-memory and the test runs in a synctest bubble: latency,
// seek delays, teardown and the fetcher's own timers all pass on the fake
// clock, and every check runs on an event, a command reaching a server.
// Nothing depends on how fast the machine running it is.
func TestPrefetchShareChangesUnderLoadRespectConnectionLimits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) { testPrefetchShareChangesUnderLoad(t, false) })
}

// The same load against servers slow to let go: each keeps a dropped socket
// counted for two refusal pauses after it sees the close, so with the seeks
// dropping sockets back to back it is holding two or three at any moment. The
// capacity a server admits for this account then really is lower than its
// limit, and a pool that learns that lower capacity is right to, as long as:
//
//   - a learned cap is never below the connections the server was actually
//     serving, by its own count, when the pool learned it;
//   - refused handshakes stay bounded (no hammering);
//   - once the seeks stop, the cap widens back to the configured size
//     through the normal widening steps;
//   - viewers' reads keep completing with the right bytes.
//
// A cap is not required here, only allowed: whether a pool runs into the
// lower capacity depends on how demand and the dropped sockets line up.
func TestConnectionCapUnderExtremeSeekChurnRecovers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) { testPrefetchShareChangesUnderLoad(t, true) })
}

func testPrefetchShareChangesUnderLoad(t *testing.T, extreme bool) {
	const (
		latency = 15 * time.Millisecond
		ids     = 64
		// A redial refused during teardown is retried after this pause, as
		// the default 500 ms is for real servers.
		refusalPause = 200 * time.Millisecond
		// A seek's article takes this long to answer, so it is always
		// canceled mid-request. An abandoned BODY waits up to
		// abandonedBodyStatusWait for its reply to drain and keep the
		// socket; this one answers later, so the pool must drop the socket
		// while the server still counts it until seekDelay+teardown.
		seekDelay = abandonedBodyStatusWait + 100*time.Millisecond
		seekers   = 4
		// Once background work on every provider is within a new share,
		// the phase runs on until each server has answered this many more
		// commands.
		settledCommands = 600
		// A phase that never settles fails here, on the fake clock.
		phaseLimit = time.Minute
		// A learned cap widens one connection per step, 5 s at first and
		// doubling up to this while a widened level is refused again.
		widenMax = 20 * time.Second
		// How often the extreme run samples the pools and servers, at
		// moments when every goroutine in the bubble is blocked.
		sampleEvery = 5 * time.Millisecond
	)
	// A server tears a closed socket down within a round trip of seeing
	// the client's close: redials already in flight are refused, and the
	// retries after the pause find it gone. In the extreme run it keeps
	// each socket for two refusal pauses, so with sockets dropped this
	// often it is always holding a few.
	teardown := latency
	if extreme {
		teardown = 2 * refusalPause
	}
	type prov struct {
		s     *nntptest.Server
		p     config.UsenetProvider
		conns int
	}
	var provs []prov
	for i, conns := range []int{8, 6} {
		s := nntptest.Start(t, nntptest.Options{Pipe: true, MaxConns: conns, Latency: latency, TeardownDelay: teardown})
		for n := range ids {
			addSeg(t, s, fmt.Sprintf("a%d@x", n), []byte(fmt.Sprintf("article %d", n)))
		}
		for n := range seekers * 4 {
			addSeg(t, s, fmt.Sprintf("s%d@x", n), []byte(fmt.Sprintf("seek %d", n)))
		}
		p := s.Provider(fmt.Sprintf("p%d", i), conns)
		p.Priority = i
		provs = append(provs, prov{s, p, conns})
	}
	providers := []config.UsenetProvider{provs[0].p, provs[1].p}
	share := func(percent int) config.Usenet {
		return config.Usenet{Providers: providers, MinIdle: -1, PrefetchSharePercent: percent}
	}
	f := newFetcher(t, providers, Options{
		PrefetchFraction: share(50).PrefetchFraction(),
		DialContext:      nntptest.Dialer(provs[0].s, provs[1].s),
		limits:           limitTiming{refusalPause: refusalPause, widenMax: widenMax},
	})
	start := time.Now()

	// One phase per share setting. Background work on a provider has
	// settled once a check finds it within the new share: the slots it held
	// before the change have been released. From then on every check must
	// find it within the share. A learned cap changes the share's slot
	// count too, so background work settles again after one.
	type phase struct {
		percent     int
		frac        float64
		settled     []bool
		size        []int // connections each provider ran at when it settled
		commands    []int // checks since settling
		maxPrefetch []int
		over        string // first check that found background work over the share
		live        int64
		done        chan struct{}
	}
	var (
		mu      sync.Mutex
		cur     *phase
		learned string // first check that found a provider below its size
	)
	newPhase := func(percent int) *phase {
		return &phase{
			percent: percent, frac: share(percent).PrefetchFraction(),
			settled: make([]bool, len(provs)), size: make([]int, len(provs)),
			commands: make([]int, len(provs)), maxPrefetch: make([]int, len(provs)),
			done: make(chan struct{}),
		}
	}
	check := func(i int) {
		// The stats are read under mu, as the phase switch is made: a
		// snapshot from before a share change must not settle the new
		// phase.
		mu.Lock()
		defer mu.Unlock()
		st := statsFor(f, provs[i].p.ID)
		if !extreme && learned == "" && (st.LimitRefusals != 0 || st.LimitLearned || st.MaxConnections != provs[i].conns) {
			learned = fmt.Sprintf("provider %d: %d refusals taken as a limit (%d sockets refused), max connections %d of %d",
				i, st.LimitRefusals, provs[i].s.Stats().Rejected, st.MaxConnections, provs[i].conns)
		}
		ph := cur
		if ph == nil {
			return
		}
		limit := max(1, int(float64(st.MaxConnections)*ph.frac))
		if ph.settled[i] && st.MaxConnections != ph.size[i] {
			ph.settled[i] = false
		}
		if !ph.settled[i] {
			if st.PrefetchActive > limit {
				return
			}
			ph.settled[i], ph.size[i] = true, st.MaxConnections
		}
		if st.PrefetchActive > limit && ph.over == "" {
			ph.over = fmt.Sprintf("provider %d holds %d prefetch slots, cap %d", i, st.PrefetchActive, limit)
		}
		ph.maxPrefetch[i] = max(ph.maxPrefetch[i], st.PrefetchActive)
		ph.commands[i]++
		for j := range provs {
			if ph.commands[j] < settledCommands {
				return
			}
		}
		select {
		case <-ph.done:
		default:
			close(ph.done)
		}
	}

	// Seek articles: a request for one is canceled as soon as a server
	// starts answering it (started), like a chunk of a position the viewer
	// left. The server still counts the dropped socket while it finishes
	// the answer and tears it down. Every command a server receives runs
	// the checks.
	var started sync.Map // article id -> chan struct{}
	for i, pr := range provs {
		pr.s.SetFault(func(cmd, arg string) nntptest.Fault {
			check(i)
			if cmd != "BODY" || !strings.HasPrefix(arg, "s") {
				return nntptest.Fault{}
			}
			if ch, ok := started.LoadAndDelete(arg); ok {
				close(ch.(chan struct{}))
			}
			return nntptest.Fault{Delay: seekDelay}
		})
	}

	// In the extreme run, a learned cap must cover what the server was
	// serving when it was learned. Sampled when every goroutine in the
	// bubble is blocked, so the server's count and the pool's agree: the
	// server serves our established sockets, handshakes still in flight
	// (they raise the cap when they complete) and sockets still closing.
	var capLow atomic.Value // string: first cap found below what the server served
	sample := func() {
		for i, pr := range provs {
			p := poolFor(t, f, pr.p.ID)
			p.mu.Lock()
			size, limited := p.effectiveLocked(), p.limitedLocked()
			pending := p.limit.dialing + p.limit.closing
			p.mu.Unlock()
			ss := pr.s.Stats()
			if served := ss.Serving - pending; limited && size < served && capLow.Load() == nil {
				capLow.Store(fmt.Sprintf("provider %d: cap %d below the %d established sockets the server was serving (%d ghosts it still held)",
					i, size, served, ss.Active-ss.Serving))
			}
		}
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	seekCtx, stopSeeks := context.WithCancel(ctx)
	defer stopSeeks()
	prefetchCtx, stopPrefetch := context.WithCancel(ctx)
	defer stopPrefetch()
	var (
		wg       sync.WaitGroup
		next     atomic.Int64
		liveDone atomic.Int64
		liveErr  atomic.Value
	)
	load := func(ctx context.Context, prio core.Priority) {
		defer wg.Done()
		for ctx.Err() == nil {
			n := next.Add(1) % ids
			body, err := f.Body(ctx, fmt.Sprintf("a%d@x", n), nil, prio)
			if ctx.Err() != nil {
				return
			}
			switch {
			case err != nil && prio == core.PriorityLive:
				liveErr.Store(err)
			case prio == core.PriorityLive && !bytes.Equal(body, []byte(fmt.Sprintf("article %d", n))):
				liveErr.Store(fmt.Errorf("article %d: read %q", n, body))
			case prio == core.PriorityLive:
				liveDone.Add(1)
			}
		}
	}
	for range 32 {
		wg.Add(1)
		go load(prefetchCtx, core.PriorityPrefetch)
	}
	for range 3 {
		wg.Add(1)
		go load(ctx, core.PriorityLive)
	}
	var canceled atomic.Int64
	seek := func(k int) {
		defer wg.Done()
		for n := 0; seekCtx.Err() == nil; n++ {
			id := fmt.Sprintf("s%d@x", k*4+n%4)
			ch := make(chan struct{})
			started.Store(id, ch)
			sctx, scancel := context.WithCancel(seekCtx)
			done := make(chan struct{})
			go func() {
				defer close(done)
				_, _ = f.Body(sctx, id, nil, core.PriorityPrefetch)
			}()
			select {
			case <-ch:
				canceled.Add(1)
			case <-done:
			case <-seekCtx.Done():
			}
			scancel()
			<-done
			started.Delete(id)
		}
	}
	for k := range seekers {
		wg.Add(1)
		go seek(k)
	}
	if extreme {
		wg.Go(func() {
			for ctx.Err() == nil {
				time.Sleep(sampleEvery)
				synctest.Wait()
				sample()
			}
		})
	}

	var results []*phase
	for _, percent := range []int{50, 25, 90} {
		ph := newPhase(percent)
		live0 := liveDone.Load()
		mu.Lock()
		f.UpdateConfig(share(percent))
		cur = ph
		mu.Unlock()
		select {
		case <-ph.done:
		case <-time.After(phaseLimit):
			mu.Lock()
			t.Fatalf("share %d%%: background work did not settle within the share (settled %v, checks since %v)", percent, ph.settled, ph.commands)
		}
		mu.Lock()
		ph.live = liveDone.Load() - live0
		over := ph.over
		mu.Unlock()
		if over != "" {
			t.Fatalf("share %d%%: %s", percent, over)
		}
		results = append(results, ph)
	}
	mu.Lock()
	cur = nil
	first := learned
	mu.Unlock()

	// The seeks stop: no more dropped sockets. Viewers keep reading, and
	// every provider returns to its configured size by widening.
	stopSeeks()
	stopPrefetch()
	churnEnd := time.Now()
	var refusedInChurn []int
	for _, pr := range provs {
		refusedInChurn = append(refusedInChurn, pr.s.Stats().Rejected)
	}
	recoverBy := churnEnd.Add(time.Duration(provs[0].conns) * widenMax)
	for {
		recovered := true
		for _, pr := range provs {
			if statsFor(f, pr.p.ID).MaxConnections != pr.conns {
				recovered = false
			}
		}
		if recovered {
			break
		}
		if time.Now().After(recoverBy) {
			for i, pr := range provs {
				st := statsFor(f, pr.p.ID)
				t.Logf("provider %d: max connections %d of %d", i, st.MaxConnections, pr.conns)
			}
			t.Fatalf("a learned cap did not widen back within %v of the seeks stopping", recoverBy.Sub(churnEnd))
		}
		time.Sleep(100 * time.Millisecond)
	}
	recovered := time.Since(churnEnd)
	cancel()
	wg.Wait()

	if first != "" {
		t.Fatal(first)
	}
	if msg, _ := capLow.Load().(string); msg != "" {
		t.Fatal(msg)
	}
	churn := churnEnd.Sub(start)
	var teardowns int64
	for i, pr := range provs {
		st := statsFor(f, pr.p.ID)
		ss := pr.s.Stats()
		if ss.MaxActive > pr.conns {
			t.Fatalf("provider %d: %d sockets at most, limit %d", i, ss.MaxActive, pr.conns)
		}
		t.Logf("provider %d: %d sockets opened, %d redials refused during teardown, retried; %d refusals taken as a limit; %d handshakes refused in %v",
			i, ss.Accepted, st.TeardownRefusals, st.LimitRefusals, refusedInChurn[i], churn.Round(time.Millisecond))
		// Each refusal round is a pause apart and refuses at most the
		// dials in flight, a pool's size: no more than one pool's worth
		// of refused handshakes per refusal pause.
		if bound := int(churn/refusalPause) * pr.conns / 4; refusedInChurn[i] > bound {
			t.Fatalf("provider %d: %d handshakes refused in %v, want at most %d", i, refusedInChurn[i], churn, bound)
		}
		teardowns += st.TeardownRefusals
	}
	if extreme {
		t.Logf("caps back to the configured size %v after the seeks stopped", recovered.Round(time.Millisecond))
	}
	if teardowns == 0 {
		t.Fatal("no redial was refused during teardown; the seeks proved nothing")
	}
	if canceled.Load() == 0 {
		t.Fatal("no background request was canceled mid-article; the seeks proved nothing")
	}
	t.Logf("%d background requests canceled mid-article", canceled.Load())

	if err, _ := liveErr.Load().(error); err != nil {
		t.Fatalf("a viewer's read failed: %v", err)
	}
	for _, r := range results {
		if r.live == 0 {
			t.Fatalf("share %d%%: no viewer read was served", r.percent)
		}
		t.Logf("share %d%%: max prefetch slots %v, viewer reads %d", r.percent, r.maxPrefetch, r.live)
	}
	// The cap moved both ways: 25% holds the first provider to 2 of 8
	// (checked above), while 90% admits more than 50% did (4 of 8). A
	// learned cap moves the slot counts too, so only without one.
	if low, high := results[0].maxPrefetch[0], results[2].maxPrefetch[0]; !extreme && high <= low {
		t.Fatalf("raising the share to 90%% admitted %d prefetch slots, no more than %d at 50%%", high, low)
	}
}

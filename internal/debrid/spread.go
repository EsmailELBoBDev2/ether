package debrid

import (
	"context"
	"fmt"
	"sync/atomic"

	"github.com/braedonsaunders/ether/internal/config"
)

// errPlaySpread takes a queued read off a full server; rangeGet sends it to the
// server its title moved to.
var errPlaySpread = fmt.Errorf("debrid: play moved to a quieter server: %w", ErrTransient)

// edgeWantedKey carries a func() bool that is asked once more before a
// search moves the title to the server it found.
type edgeWantedKey struct{}

const (
	spreadSearching int32 = iota
	spreadMoving          // a quieter server delivered its sample first
	spreadStaying         // the title's own server had a connection first
)

// spreadSearch looks for a quieter server while reads of a new play queue for
// their own. Whichever answers first wins.
type spreadSearch struct {
	state atomic.Int32
	reads atomic.Int32       // that queue for the title's own server
	stop  context.CancelFunc // ends the search
	moved context.Context    // ends when the title has moved
}

// stay ends the search: the title's own server serves it.
func (s *spreadSearch) stay() {
	if s.state.CompareAndSwap(spreadSearching, spreadStaying) {
		s.stop()
	}
}

// spreads reports an account whose owner lets new plays move off a full server.
func (e *Engine) spreads(p Payload) bool {
	if p.Kind != config.DebridTorBox || p.URL == "" || p.IsDirect() || p.IsPluginProvider() || e.svc == nil || e.backoff == nil {
		return false
	}
	account := e.svc.entryByID(p.Provider)
	return account != nil && account.config().SpreadPlays
}

// budget names the connection budget a request to addr counts against. An
// account that spreads its plays has one for each server: with a common one, a
// full server would use it up, and a title would wait on the next server too.
func (e *Engine) budget(p Payload, addr string) string {
	if addr == "" || !e.spreads(p) {
		return mediaBudget
	}
	return mediaBudget + " " + addr
}

// spreadTotal is the budget that requests with a budget for each server also
// count against together. TorBox once allowed 16 connections from one address
// (changelog v3.5) and has not said whether that still holds.
const (
	spreadTotal            = mediaBudget + " total"
	spreadTotalConnections = 16
)

// mediaSlot waits for a connection of the budget, and of the common total if
// the budget is for one server.
func (e *Engine) mediaSlot(ctx context.Context, budget string, urgent func() bool, preempt context.CancelFunc) (func(), error) {
	server, err := e.mediaGate.acquire(ctx, budget, urgent, preempt)
	if err != nil || budget == mediaBudget {
		return server, err
	}
	total, err := e.mediaGate.acquire(ctx, spreadTotal, urgent, preempt)
	if err != nil {
		server()
		return nil, err
	}
	return func() { total(); server() }, nil
}

// tryMediaSlot is mediaSlot without the wait.
func (e *Engine) tryMediaSlot(budget string) (func(), bool) {
	server, ok := e.mediaGate.tryAcquire(budget)
	if !ok || budget == mediaBudget {
		return server, ok
	}
	total, ok := e.mediaGate.tryAcquire(spreadTotal)
	if !ok {
		server()
		return nil, false
	}
	return func() { total(); server() }, true
}

// budgetOf is budget for the title that a request reads.
func (e *Engine) budgetOf(ctx context.Context, addr string) string {
	f, _ := ctx.Value(fileWarmYieldKey{}).(*remoteFile)
	if f == nil {
		return mediaBudget
	}
	p, _ := f.payload()
	return e.budget(p, addr)
}

// newPlay lets a pressed Play move until its server serves it. A title that
// somebody is already playing stays where it is.
func (f *remoteFile) newPlay() {
	if f.playback.Load() > 0 {
		return
	}
	f.mu.Lock()
	f.maySpread = true
	f.mu.Unlock()
}

// servedHere keeps a title on the server that had a connection for it.
func (f *remoteFile) servedHere() {
	f.mu.Lock()
	f.maySpread = false
	f.mu.Unlock()
}

// spreadWhileQueued is called before a read asks for a connection to addr. If
// the read of a new play would have to wait, a search for a quieter server runs
// meanwhile, and the returned context ends when the title has moved there. The
// caller reports whether its own server had a connection; the answer is whether
// the read has to go to the new server instead.
func (e *Engine) spreadWhileQueued(ctx context.Context, addr string) (context.Context, func(admitted bool) bool) {
	none := func(bool) bool { return false }
	f, _ := ctx.Value(fileWarmYieldKey{}).(*remoteFile)
	if f == nil || !providerPlayback(ctx) {
		return ctx, none
	}
	if !e.gate.full(addr) {
		f.servedHere()
		return ctx, none
	}
	s := f.spreadFrom(addr)
	if s == nil {
		return ctx, none
	}
	s.reads.Add(1)
	queued, cancel := context.WithCancel(ctx)
	unhook := context.AfterFunc(s.moved, cancel)
	return queued, func(admitted bool) bool {
		unhook()
		cancel()
		if last := s.reads.Add(-1) == 0; admitted || last && s.moved.Err() == nil {
			s.stay() // served, or nobody waits any more
		}
		return !admitted && s.moved.Err() != nil && ctx.Err() == nil
	}
}

// spreadFrom returns the running search for this title, or starts the one a new
// play may have. It is nil when the title stays on its server.
func (f *remoteFile) spreadFrom(addr string) *spreadSearch {
	p, _ := f.payload()
	if dialAddr(p.URL) != addr || !f.e.spreads(p) {
		return nil
	}
	if f.e.mediaGate.full(spreadTotal) {
		return nil // it would wait on any server
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if s := f.spread; s != nil && s.state.Load() == spreadSearching {
		return s
	}
	if !f.maySpread || f.ctx.Err() != nil || f.closed || f.discovering || f.routeDegraded {
		return nil
	}
	select {
	case f.rerouteSem <- struct{}{}:
	default: // a recovery is already looking for a server
		return nil
	}
	f.maySpread = false
	// The servers this account has used are tested one by one, each with a
	// probe's time, for as long as a read queues. A connection to the title's
	// own server ends the search at once, as does closing the title or a new
	// link.
	ctx, cancel := context.WithCancel(context.WithValue(f.ctx, edgeDiscoveryKey{}, true))
	moved, markMoved := context.WithCancel(context.Background())
	s := &spreadSearch{stop: cancel, moved: moved}
	f.spread, f.discovering, f.huntCancel = s, true, cancel
	seq := f.huntSeq
	f.huntSeq++
	go func() {
		defer cancel()
		if f.moveToQuieter(ctx, p, s) {
			markMoved()
		} else {
			s.state.CompareAndSwap(spreadSearching, spreadStaying)
		}
		f.mu.Lock()
		<-f.rerouteSem
		f.discovering = false
		if seq == f.huntSeq-1 {
			f.huntCancel = nil
		}
		f.mu.Unlock()
	}()
	return s
}

// moveToQuieter finds a server with a free connection the way a discovery does.
func (f *remoteFile) moveToQuieter(ctx context.Context, p Payload, s *spreadSearch) bool {
	skip := make(map[string]bool)
	hosts := append(f.e.recent.freshest(p.Provider, "", nil, f.e.now()), f.e.svc.knownCDNHosts(ctx, p.Provider)...)
	for _, host := range hosts {
		if u := withHost(p.URL, host); f.e.gate.full(dialAddr(u)) {
			skip[p.Provider+"|"+u] = true
		}
	}
	ctx = context.WithValue(ctx, edgeWantedKey{}, func() bool {
		return s.state.CompareAndSwap(spreadSearching, spreadMoving)
	})
	usable := func(u string) bool { return u != "" }
	_, replayed := f.rerouteWave(ctx, p.URL, usable, 0, skip, false, max(1, len(hosts)))
	if replayed {
		now, _ := f.payload()
		f.e.log.Info("debrid play moved to a quieter media host", "release", f.id,
			"busyHost", urlHost(p.URL), "host", urlHost(now.URL))
	}
	return replayed
}

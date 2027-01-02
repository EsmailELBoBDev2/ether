package debrid

import (
	"context"
	"time"

	"github.com/braedonsaunders/ether/internal/config"
)

const (
	// spreadWindow is how long a title counts on its server after a playback
	// read. Players fill their buffer in bursts and then pause.
	spreadWindow = 30 * time.Second
	spreadProbes = 2 // quieter servers one Play may try
)

// edgeWantedKey carries a func() bool that is asked once more before a
// search moves the title to the server it found.
type edgeWantedKey struct{}

// hostUse is the most connections a title's playback recently needed at once,
// and on which server.
type hostUse struct {
	addr string
	at   time.Time
	peak int
}

// spreads reports an account whose owner lets new plays move off a busy server.
func (e *Engine) spreads(p Payload) bool {
	if p.Kind != config.DebridTorBox || p.URL == "" || p.IsDirect() || p.IsPluginProvider() || e.svc == nil || e.backoff == nil {
		return false
	}
	account := e.svc.entryByID(p.Provider)
	return account != nil && account.config().SpreadPlays
}

// noteHostUse counts a playback read that was just answered. Requests that
// still wait for a connection to the server hold a slot of the file as well.
func (f *remoteFile) noteHostUse(ctx context.Context, p Payload) {
	if !providerPlayback(ctx) || !f.e.spreads(p) {
		return
	}
	addr, now, inUse := dialAddr(p.URL), f.e.now(), len(f.conns)
	f.mu.Lock()
	if f.use.addr != addr || now.Sub(f.use.at) > spreadWindow {
		f.use = hostUse{addr: addr}
	}
	f.use.at, f.use.peak = now, max(f.use.peak, inUse)
	f.mu.Unlock()
}

// hostLoad sums what the other titles being played need of each server.
func (e *Engine) hostLoad(except *remoteFile) map[string]int {
	now, load := e.now(), map[string]int{}
	e.mu.Lock()
	defer e.mu.Unlock()
	for f := range e.reading {
		if f == except {
			continue
		}
		f.mu.Lock()
		use := f.use
		f.mu.Unlock()
		if use.addr != "" && now.Sub(use.at) <= spreadWindow {
			load[use.addr] += use.peak
		}
	}
	return load
}

func (e *Engine) hostFull(load map[string]int, raw string) bool {
	addr := dialAddr(raw)
	limit, _ := e.limit.current(addr)
	return load[addr] >= limit
}

// spreadPlay looks for a quieter server when other titles already need every
// connection to this one's. The title starts on its own server without waiting
// and moves only to one that delivered a sample in time, and only if its own
// server is still full by then. A title that somebody
// is playing stays where it is. The channel closes when the search ends; it is
// nil when there was no reason for one.
func (f *remoteFile) spreadPlay() <-chan struct{} {
	p, _ := f.payload()
	if !f.e.spreads(p) || f.playback.Load() > 0 {
		return nil
	}
	load := f.e.hostLoad(f)
	if !f.e.hostFull(load, p.URL) || f.e.isStored(f.id, p) {
		return nil
	}
	f.mu.Lock()
	if f.ctx.Err() != nil || f.closed || f.discovering || f.routeDegraded || f.e.now().Sub(f.use.at) <= spreadWindow {
		f.mu.Unlock()
		return nil
	}
	select {
	case f.rerouteSem <- struct{}{}:
	default: // a recovery is already looking for a server
		f.mu.Unlock()
		return nil
	}
	// A recovery waits for this search, so all of it gets one probe's time.
	// Closing the title or a new link ends it, like a discovery.
	ctx, cancel := context.WithTimeout(context.WithValue(f.ctx, edgeDiscoveryKey{}, true), edgeProbeBudget)
	f.discovering, f.huntCancel = true, cancel
	seq := f.huntSeq
	f.huntSeq++
	f.mu.Unlock()
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer cancel()
		defer func() {
			f.mu.Lock()
			<-f.rerouteSem
			f.discovering = false
			if seq == f.huntSeq-1 {
				f.huntCancel = nil
			}
			f.mu.Unlock()
		}()
		skip := make(map[string]bool)
		hosts := append(f.e.recent.freshest(p.Provider, "", nil, f.e.now()), f.e.svc.knownCDNHosts(ctx, p.Provider)...)
		for _, host := range hosts {
			if u := withHost(p.URL, host); f.e.hostFull(load, u) {
				skip[p.Provider+"|"+u] = true
			}
		}
		stillFull := func() bool { return f.e.hostFull(f.e.hostLoad(f), p.URL) }
		ctx := context.WithValue(ctx, edgeWantedKey{}, stillFull)
		usable := func(u string) bool { return u != "" }
		if _, replayed := f.rerouteWave(ctx, p.URL, usable, 0, skip, false, spreadProbes); replayed {
			now, _ := f.payload()
			f.e.log.Info("debrid play moved to a quieter media host", "release", f.id,
				"busyHost", urlHost(p.URL), "host", urlHost(now.URL))
		}
	}()
	return done
}

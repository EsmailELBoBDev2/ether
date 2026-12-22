package usenet

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/debuggate"
	"github.com/braedonsaunders/ether/internal/yenc"
)

const (
	// startupRaceAfter is how many providers must have refused the article,
	// in this pass or remembered from a recent one, to start the race.
	startupRaceAfter = 1
	// Bound the wait for a provider to start sending. The winner is read
	// to the end like any other BODY.
	startupRaceTimeout = 3 * time.Second
)

// startupRaceWanted reports whether a pass for this read may race: only the
// opening BODY reads of a copy carry the marker, and metered, cache-fill or
// background reads never race.
func startupRaceWanted(ctx context.Context, kind string) bool {
	return kind == "fetch-body" && core.IsStartupArticle(ctx) && !core.MeteredUsenetBody(ctx)
}

type raceMiss struct {
	p   *pool
	err error
}

// raceOutcome is what the asked providers answered to BODY. Only their own
// "no such article" is a miss. Errors, silence and answers that came after
// the winner are undecided: the ordinary loop asks those providers itself.
type raceOutcome struct {
	asked   int
	missing []raceMiss
	present int   // started sending
	winner  *pool // delivered part
	part    *yenc.Part
}

type raceAnswer struct {
	p       *pool
	part    *yenc.Part
	started bool
	err     error
}

// startupBodyRace asks unmetered providers with spare capacity for an
// opening BODY. The first sender wins. A skipped provider remains for the
// normal loop, as does one that did not give a definitive reply.
func (f *Fetcher) startupBodyRace(ctx context.Context, id string, groups []string, prio core.Priority, rest []*pool, known []string, live *hedgeRace) (out raceOutcome) {
	var admitted []*pool
	for _, p := range rest {
		if p.cfg.Backfill || p.cfg.Metered || slices.Contains(known, p.key) ||
			p.brk.allow() != nil || p.spare(prio, time.Time{}) <= 0 || ctx.Err() != nil ||
			!p.sem.TryAcquire(prio) {
			continue
		}
		p.mu.Lock()
		if p.closed {
			p.mu.Unlock()
			p.sem.Release(prio)
			continue
		}
		p.bodyWG.Add(1)
		p.mu.Unlock()
		admitted = append(admitted, p)
	}
	if len(admitted) < 2 || !live.beginRefusalRace() {
		for _, p := range admitted {
			p.sem.Release(prio)
			p.bodyWG.Done()
		}
		return out
	}
	out.asked = len(admitted)
	started := time.Now()
	// A loser still waiting for its reply finishes on its own within the
	// timeout, so its connection stays usable.
	base, cancelAll := context.WithCancel(context.WithoutCancel(ctx))
	stopCaller := context.AfterFunc(ctx, cancelAll)
	defer stopCaller()

	var mu sync.Mutex
	var winner *pool
	expired := false
	cancels := map[*pool]context.CancelFunc{}
	claim := func(p *pool) bool {
		mu.Lock()
		defer mu.Unlock()
		if winner == p {
			return true // the pool retried the winner on another connection
		}
		if winner != nil || expired {
			return false
		}
		winner = p
		return true
	}
	answers := make(chan raceAnswer, out.asked)
	var wg sync.WaitGroup
	mu.Lock()
	for _, p := range admitted {
		rctx, cancel := context.WithCancel(base)
		cancels[p] = cancel
		wg.Go(func() {
			defer p.bodyWG.Done()
			defer cancel()
			stopPool := context.AfterFunc(p.ctx, cancel)
			defer stopPool()
			a := raceAnswer{p: p}
			begin := func() bool {
				a.started = true
				return claim(p)
			}
			a.part, a.err = f.raceBody(rctx, p, id, groups, prio, begin)
			answers <- a
		})
	}
	mu.Unlock()
	timeout := time.AfterFunc(startupRaceTimeout, func() {
		mu.Lock()
		defer mu.Unlock()
		expired = true
		for p, cancel := range cancels {
			if p != winner {
				cancel()
			}
		}
	})
	go func() {
		wg.Wait()
		timeout.Stop()
		cancelAll()
	}()

	note := func(a raceAnswer) {
		var reply *ProtocolError
		if errors.Is(a.err, ErrNoSuchArticle) && errors.As(a.err, &reply) && reply.Cmd == "BODY" {
			out.missing = append(out.missing, raceMiss{a.p, a.err})
		} else if a.started {
			out.present++
		}
	}
	for range out.asked {
		select {
		case <-ctx.Done():
			// Keep refusals that were already delivered to the race, without
			// waiting for unanswered providers to unwind.
			cancelAll()
			for {
				select {
				case a := <-answers:
					note(a)
				default:
					return out
				}
			}
		case a := <-answers:
			note(a)
			if a.err == nil {
				out.winner, out.part = a.p, a.part
			}
		}
		if out.winner != nil {
			break
		}
	}
	if debuggate.Enabled(ctx, f.log) {
		f.log.Debug("usenet: startup body race",
			"asked", out.asked,
			"missing", len(out.missing),
			"undecided", out.asked-len(out.missing)-out.present,
			"served", out.winner != nil,
			"duration", time.Since(started),
		)
	}
	return out
}

// startupConn owns a reserved slot. A cold attempt uses the pool's
// speculative dial path, which never queues for a socket or handshake slot.
func (p *pool) startupConn(ctx context.Context, prio core.Priority, preferFresh bool) (*Conn, error) {
	if err := ctx.Err(); err != nil {
		p.sem.Release(prio)
		return nil, err
	}
	if err := p.brk.idleAllowed(); err != nil {
		p.sem.Release(prio)
		return nil, err
	}
	var c *Conn
	var err error
	if !preferFresh {
		c, err = p.takeIdle()
	}
	if err == nil && c == nil {
		// Like a hedge, speculative startup work leaves recovery probes to
		// demand work and never changes the learned cap on a transient limit.
		probe, admitErr := p.brk.admit()
		if probe != 0 {
			p.brk.releaseProbe(probe)
			admitErr = ErrProviderBackoff
		}
		if admitErr == nil {
			p.mu.Lock()
			p.limit.hedgeReserved++
			p.mu.Unlock()
			c, err = p.dialHedge(ctx)
		} else {
			err = admitErr
		}
	}
	if err != nil {
		p.sem.Release(prio)
		return nil, err
	}
	return c, nil
}

func (f *Fetcher) raceBody(ctx context.Context, p *pool, id string, groups []string, prio core.Priority, begin func() bool) (*yenc.Part, error) {
	start := time.Now()
	var part *yenc.Part
	var refusal error
	var wire int64
	first, bodyStarted, selected := true, false, false
	err := p.withConnAttempts(ctx, prio, 2, true, func(preferFresh bool) (*Conn, error) {
		if !first && (!selected || p.spare(prio, time.Time{}) <= 0 || !p.sem.TryAcquire(prio)) {
			return nil, errHedgeDialSkipped
		}
		first = false
		return p.startupConn(ctx, prio, preferFresh)
	}, func(ctx context.Context, c *Conn) error {
		c.bodyStarted = false
		if p.o.UseGroup && len(groups) > 0 && !slices.Contains(groups, c.CurrentGroup()) {
			if err := c.Group(ctx, groups[0]); err != nil && !errors.Is(err, ErrNoSuchGroup) {
				return err
			}
		}
		before := c.wireBytes()
		defer func() { wire += c.wireBytes() - before }()
		br, err := c.body(ctx, id, nil, nil)
		if err != nil {
			if errors.Is(err, ErrNoSuchArticle) {
				refusal = err
			}
			return err
		}
		bodyStarted = true
		if !begin() {
			_ = br.Close() // drain unmetered losers without blaming the provider
			return errBodyRaceSettled
		}
		selected = true
		if progress := core.SourceProgressFrom(ctx); progress != nil && progress.Received != nil {
			c.wireConn.onRead = progress.Received
			defer func() { c.wireConn.onRead = nil }()
			if buffered := c.r.Buffered(); buffered > 0 {
				progress.Received(buffered)
			}
		}
		limit := articleDecodeLimit(ctx)
		part, err = c.decodeOpen(ctx, id, br, &yenc.DecodeOptions{MaxSize: articleDecodeSize(p.o.MaxArticleSize, limit)})
		return articleDecodeError(err, p.o.MaxArticleSize, limit)
	})
	if err == errBodyRaceSettled {
		return nil, err
	}
	// Cancellation can supersede a command's error in the pool, but a
	// parsed BODY refusal is still evidence about this provider.
	if refusal != nil {
		err = refusal
	}
	p.statTrust.noteBodyResult(id, err, bodyStarted, ctx)
	switch {
	case err == nil:
		p.brk.success()
		p.articles.Add(1)
		err = validateArticleSlot(ctx, part)
	case errors.Is(err, ErrNoSuchArticle):
		p.bodyMisses.Add(1)
		var pe *ProtocolError
		if errors.As(err, &pe) && pe.Code == 451 {
			p.bodyTakedowns.Add(1)
		}
	}
	if debuggate.Enabled(ctx, f.log) {
		f.logBodyFetch(p, prio, part, "wire_bytes", wire, time.Since(start), 0, false, err)
	}
	if err != nil {
		return nil, err
	}
	return part, nil
}

package debrid

import (
	"context"
	"errors"
	"time"

	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/core"
)

const (
	addsPerMinute = 12

	// TorBox documents 300 requests a minute for an account. One over it
	// refuses all of them for five minutes, so 60 are left for other apps.
	torBoxCallsPerMinute = 240
	// TorBox refuses the link after about 100 in five minutes, as measured by
	// the zurg project. This is its pace of 15 a minute, over the whole window.
	torBoxLinksPerWindow = 75
	torBoxLinkWindow     = 5 * time.Minute

	// Debrid-Link documents a wait of about an hour after floodDetected.
	debridLinkFloodPause = time.Hour
)

// callsPerMinute is the account's budget for requests other than adds.
func (p *accountPacer) callsPerMinute() int {
	switch p.kind {
	case config.DebridRealDebrid:
		// Documented: 250 a minute, refused ones included. The adds, the adds
		// with a cached hint and Keep's own add window come out of it.
		return 250 - addsPerMinute - 2*rdHintedAddsPerMinute
	case config.DebridAllDebrid:
		// Documented: 600 a minute. 100 are left for retries and other apps.
		return 500 - addsPerMinute
	case config.DebridEasyDebrid, config.DebridDebrider:
		return 60 // conservative Ether limit until the upstream budget is known
	}
	return 120
}

// parallelCalls is how many API calls an account of this kind has in flight
// at most. AllDebrid documents 12 a second; the others are what the zurg
// project runs with. TorBox was measured to refuse at about 40.
func parallelCalls(kind string) int {
	switch kind {
	case config.DebridTorBox:
		return 16
	case config.DebridAllDebrid:
		return 12
	case config.DebridPremiumize, config.DebridDebridLink, config.DebridOffcloud:
		return 8
	}
	return providerParallel
}

// reserveTorBox takes the request's place in TorBox's budgets. Play waits for
// one; other work is refused once two thirds are used, which leaves the rest
// for Play.
func (p *accountPacer) reserveTorBox(ctx context.Context, link bool) error {
	background := yieldsToPlay(ctx) || core.KeepWork(ctx)
	for {
		p.mu.Lock()
		now, until := p.clock(), p.until
		var next time.Time
		if !now.Before(until) {
			next = p.torBoxSlot(now, link, background)
		}
		p.mu.Unlock()
		switch {
		case now.Before(until):
			return p.throttleErrorAt(until)
		case next.IsZero():
			return nil
		case core.KeepWork(ctx):
			return &core.SourceCooldownError{Account: p.kind, Until: next, Cause: core.ErrWaitingForSlot}
		case background:
			return core.ErrBudgetExhausted
		}
		deadline, ok := core.DebridPlaybackDeadline(ctx)
		if ok && !next.Before(deadline) || next.Sub(now) > providerOpTimeout {
			return p.throttleErrorAt(time.Time{})
		}
		if err := p.slotWait(ctx, next.Sub(now)); errors.Is(err, context.DeadlineExceeded) {
			return p.throttleErrorAt(time.Time{})
		} else if err != nil {
			return err
		}
	}
}

// torBoxSlot takes a place in every budget the request counts against, or
// returns when all of them have one. Called under p.mu.
func (p *accountPacer) torBoxSlot(now time.Time, link, background bool) time.Time {
	free := func(times *[]time.Time, limit int, window time.Duration) time.Time {
		limit = p.windowLimit(limit, background)
		if *times = inWindow(*times, now, window); len(*times) >= limit {
			return (*times)[len(*times)-limit].Add(window)
		}
		return time.Time{}
	}
	next := free(&p.torBoxCalls, torBoxCallsPerMinute, time.Minute)
	if link {
		if at := free(&p.torBoxLinks, torBoxLinksPerWindow, torBoxLinkWindow); at.After(next) {
			next = at
		}
	}
	if !next.IsZero() {
		return next
	}
	p.torBoxCalls = append(p.torBoxCalls, now)
	if link {
		p.torBoxLinks = append(p.torBoxLinks, now)
	}
	return time.Time{}
}

// keepLinkWait is when Keep may add again, or zero for now. It asks for a link
// right after an add, and an add whose link is refused costs more readings of
// the account. So no add leaves without one, and Keep then waits for its whole
// share instead of coming back for each link.
func (p *accountPacer) keepLinkWait() time.Time {
	if p.kind != config.DebridTorBox {
		return time.Time{}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.torBoxLinks = inWindow(p.torBoxLinks, p.clock(), torBoxLinkWindow)
	if n := len(p.torBoxLinks); n >= p.windowLimit(torBoxLinksPerWindow, true) {
		return p.torBoxLinks[n-1].Add(torBoxLinkWindow)
	}
	return time.Time{}
}

// windowLimit is this node's part of limit, and of that what work other than
// Play may use.
func (p *accountPacer) windowLimit(limit int, background bool) int {
	if p.share != nil {
		limit = p.share(limit)
	}
	if background {
		limit = limit * 2 / 3
	}
	return max(limit, 1)
}

// inWindow is times without those that are window or more ago.
func inWindow(times []time.Time, now time.Time, window time.Duration) []time.Time {
	for len(times) > 0 && !now.Before(times[0].Add(window)) {
		times = times[1:]
	}
	return times
}

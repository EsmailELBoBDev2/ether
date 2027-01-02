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
// for Play. Keep comes back when all of that is free again: it reads the account
// on every return, so one return for many titles saves requests.
func (p *accountPacer) reserveTorBox(ctx context.Context, link bool) error {
	keep := core.KeepWork(ctx)
	background := keep || yieldsToPlay(ctx)
	for {
		p.mu.Lock()
		now, until := p.clock(), p.until
		var next time.Time
		if !now.Before(until) {
			next = p.torBoxSlot(now, link, background, keep)
		}
		p.mu.Unlock()
		switch {
		case now.Before(until):
			return p.throttleErrorAt(until)
		case next.IsZero():
			return nil
		case keep:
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
// returns when all of them have one; with whole set, when they are empty. Called
// under p.mu.
func (p *accountPacer) torBoxSlot(now time.Time, link, background, whole bool) time.Time {
	free := func(times *[]time.Time, limit int, window time.Duration) time.Time {
		if p.share != nil {
			limit = p.share(limit)
		}
		if background {
			limit = limit * 2 / 3
		}
		for len(*times) > 0 && !now.Before((*times)[0].Add(window)) {
			*times = (*times)[1:]
		}
		limit = max(limit, 1)
		if n := len(*times); n >= limit && whole {
			return (*times)[n-1].Add(window)
		} else if n >= limit {
			return (*times)[n-limit].Add(window)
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

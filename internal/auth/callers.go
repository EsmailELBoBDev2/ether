package auth

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/flight"
	"github.com/braedonsaunders/ether/internal/frontend/kit/clientnet"
)

// A token Ether never accepted costs a request to plex.tv, and only so many of
// those run at once for the whole server. One address on the internet gets a
// share of them: its other checks wait their turn, and once plex.tv has refused
// a good number of its tokens each check first waits a while. Tokens accepted
// before, devices on the home network and requests whose address isn't known
// are not held back.
const (
	callerChecks   = 4    // at once, of MaxConcurrentValidations
	callerWaiting  = 256  // more that may wait behind them
	allChecks      = 2048 // running or waiting, over all addresses
	callerRefusals = 20   // refused tokens before checks are spaced out
	refusalEvery   = 6 * time.Second
	checkTimeout   = 20 * time.Second
	// A token plex.tv refuses again within this is not asked about for this long.
	refusedAgain = 30 * time.Second
)

type caller struct {
	turns   chan struct{}
	checks  int       // running or waiting
	clearAt time.Time // when its refusals are forgotten
}

type callers struct {
	mu      sync.Mutex
	checks  int // running or waiting, over all addresses
	byAddr  map[string]*caller
	refused map[string]time.Time // token hash, refused once
	// sleep waits out the spacing; tests move their clock instead.
	sleep func(context.Context, time.Duration) error
}

func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// join counts a check of this address, or says that too many wait already.
func (c *callers) join(key string, now time.Time) *caller {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.checks >= allChecks {
		return nil
	}
	a := c.byAddr[key]
	if a == nil {
		if c.byAddr == nil {
			c.byAddr = map[string]*caller{}
		}
		if len(c.byAddr) >= 4096 {
			for k, idle := range c.byAddr {
				if idle.checks == 0 {
					delete(c.byAddr, k)
				}
			}
		}
		a = &caller{turns: make(chan struct{}, callerChecks)}
		c.byAddr[key] = a
	}
	if a.checks >= callerChecks+callerWaiting {
		return nil
	}
	a.checks++
	c.checks++
	return a
}

func (c *callers) leave(key string, a *caller, refused bool, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	a.checks--
	c.checks--
	if refused {
		if a.clearAt.Before(now) {
			a.clearAt = now
		}
		a.clearAt = a.clearAt.Add(refusalEvery)
		// However many were refused, a check never waits longer than one
		// interval, and they are forgotten soon after the last one.
		if latest := now.Add(callerRefusals * refusalEvery); a.clearAt.After(latest) {
			a.clearAt = latest
		}
	}
	if a.checks == 0 && !a.clearAt.After(now) && c.byAddr[key] == a {
		delete(c.byAddr, key)
	}
}

func (c *callers) spacing(a *caller, now time.Time) time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	// Not Sub first: an address without a refusal has the zero time, and Sub
	// stops at the longest duration, which subtracting from wraps around.
	return a.clearAt.Add(-(callerRefusals - 1) * refusalEvery).Sub(now)
}

// turn waits until this address may have a token checked. done reports whether
// plex.tv refused it.
func (s *Service) turn(ctx context.Context, h string) (done func(refused bool), err error) {
	free := func(bool) {}
	ip := clientnet.Caller(ctx)
	if !ip.IsValid() || clientnet.LAN(ip) || s.acceptedBefore(ctx, h) {
		return free, nil
	}
	key := clientnet.LimitKey(ip)
	a := s.callers.join(key, s.o.Now())
	if a == nil {
		return nil, flight.ErrCapacity
	}
	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	select {
	case a.turns <- struct{}{}:
	case <-ctx.Done():
		s.callers.leave(key, a, false, s.o.Now())
		return nil, flight.ErrCapacity
	}
	done = func(refused bool) {
		<-a.turns
		s.callers.leave(key, a, refused, s.o.Now())
	}
	wait := s.callers.sleep
	if wait == nil {
		wait = sleep
	}
	// Once: waiting again for what others were refused meanwhile would turn
	// this one away.
	if d := s.callers.spacing(a, s.o.Now()); d > 0 {
		if wait(ctx, d) != nil {
			done(false)
			return nil, flight.ErrCapacity
		}
	}
	return done, nil
}

// acceptedBefore covers a token whose cached answer ran out and, across a
// restart, every token Ether once let in.
func (s *Service) acceptedBefore(ctx context.Context, h string) bool {
	s.mu.RLock()
	_, cached := s.pos[h]
	s.mu.RUnlock()
	if cached {
		return true
	}
	var known bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM auth_checked_plex_tokens WHERE token_hash=?)`, h).Scan(&known)
	return err == nil && known
}

// checkToken is one check of an unknown token, within the address's share and
// the server's.
func (s *Service) checkToken(ctx context.Context, token, h string, ownerRead bool) (out validation, err error) {
	done, err := s.turn(ctx, h)
	if err != nil {
		return validation{}, err
	}
	defer func() { done(out.notShared || errors.Is(err, core.ErrUnauthorized)) }()
	if s.checking.Add(1) > int32(s.o.MaxConcurrentValidations) {
		s.checking.Add(-1)
		return validation{}, flight.ErrCapacity
	}
	defer s.checking.Add(-1)
	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	return s.validateOnce(ctx, token, h, ownerRead)
}

// refusedByPlex remembers a token from its second refusal in a short while. The
// first is not kept: a token plex.tv has only just issued can be refused once.
func (s *Service) refusedByPlex(h string) {
	now := s.o.Now()
	s.callers.mu.Lock()
	at, again := s.callers.refused[h]
	if s.callers.refused == nil || len(s.callers.refused) >= s.o.MaxCacheEntries {
		s.callers.refused = map[string]time.Time{}
	}
	s.callers.refused[h] = now
	s.callers.mu.Unlock()
	if again && now.Sub(at) < refusedAgain {
		s.rejectEntry(h, negEntry{expires: now.Add(refusedAgain)})
	}
}

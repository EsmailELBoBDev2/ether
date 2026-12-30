package auth

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"sync/atomic"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/frontend/kit/clientnet"
	"github.com/braedonsaunders/ether/internal/plextv"
	"github.com/braedonsaunders/ether/internal/store"
)

func from(addr string) context.Context {
	return clientnet.WithCaller(context.Background(), netip.MustParseAddr(addr))
}

type heldValidator struct {
	calls   atomic.Int32
	release chan struct{}
}

func (v *heldValidator) Account(context.Context, string) (*plextv.Account, error) {
	v.calls.Add(1)
	<-v.release
	return nil, core.ErrUnauthorized
}
func (*heldValidator) HasServer(context.Context, string, int64, int64) (bool, error) {
	return false, nil
}

// until waits for what other goroutines are about to do. The limit is only
// against hanging.
func until(t *testing.T, done func() bool) {
	t.Helper()
	for stop := time.Now().Add(time.Minute); !done(); time.Sleep(time.Millisecond) {
		if time.Now().After(stop) {
			t.Fatal("did not happen")
		}
	}
}

func TestOneAddressCannotHoldEveryTokenCheck(t *testing.T) {
	s, _, c := setup(t)
	s.callers.sleep = func(_ context.Context, d time.Duration) error { c.add(d); return nil }
	v := &heldValidator{release: make(chan struct{})}
	s.o.Validator = v
	const many = 30
	results := make(chan error, many+1)
	check := func(ctx context.Context, token string) {
		go func() { _, err := s.Authenticate(ctx, token); results <- err }()
	}
	for i := range many {
		check(from("203.0.113.7"), fmt.Sprint("made-up-", i))
	}
	until(t, func() bool {
		s.callers.mu.Lock()
		defer s.callers.mu.Unlock()
		a := s.callers.byAddr["203.0.113.7"]
		return a != nil && a.checks == many && v.calls.Load() >= callerChecks
	})
	if n := v.calls.Load(); n != callerChecks {
		t.Fatalf("one address has %d checks running, want %d", n, callerChecks)
	}
	check(from("198.51.100.4"), "somebody-else")
	until(t, func() bool { return v.calls.Load() == callerChecks+1 })
	close(v.release)
	// Every one of them is checked in the end: waiting is not being turned away.
	for range many + 1 {
		if err := <-results; !errors.Is(err, core.ErrUnauthorized) {
			t.Fatal(err)
		}
	}
	if n := v.calls.Load(); n != many+1 {
		t.Fatalf("%d of %d checked", n, many+1)
	}
}

func TestRefusedTokensOfOneAddressAreSpacedOut(t *testing.T) {
	s, v, c := setup(t)
	s.SetUnknownTokenRefresher(func(context.Context) error { return nil })
	var waited []time.Duration
	s.callers.sleep = func(_ context.Context, d time.Duration) error {
		waited = append(waited, d)
		c.add(d)
		return nil
	}
	const attacker = "203.0.113.7"
	if _, err := s.Authenticate(from(attacker), "owner-device"); err != nil {
		t.Fatal(err)
	}
	refuse := func(addr, token string) {
		t.Helper()
		if _, err := s.Authenticate(from(addr), token); !errors.Is(err, core.ErrUnauthorized) {
			t.Fatal(token, err)
		}
	}
	for i := range callerRefusals {
		refuse(attacker, fmt.Sprint("made-up-", i))
	}
	if len(waited) != 0 {
		t.Fatalf("held back within the allowance: %v", waited)
	}
	refuse(attacker, "one-more")
	if len(waited) != 1 || waited[0] != refusalEvery {
		t.Fatalf("waited %v, want one wait of %v", waited, refusalEvery)
	}

	// Another address, a device at home and a request without an address go on.
	refuse("198.51.100.4", "elsewhere")
	refuse("192.168.1.20", "at-home")
	if _, err := s.Authenticate(context.Background(), "no-address"); !errors.Is(err, core.ErrUnauthorized) {
		t.Fatal(err)
	}
	// So does an app let in before, after its cached answer and a restart.
	c.add(11 * time.Minute)
	s.callers.byAddr[attacker] = &caller{turns: make(chan struct{}, callerChecks), clearAt: c.now().Add(time.Hour)}
	s.mu.Lock()
	clear(s.pos)
	s.mu.Unlock()
	if u, err := s.Authenticate(from(attacker), "owner-device"); err != nil || !u.IsOwner {
		t.Fatal(u, err)
	}
	if len(waited) != 1 {
		t.Fatalf("waited %v", waited)
	}
	// A token plex.tv does know is let in after the wait, not turned away.
	v.mu.Lock()
	v.accounts["new-device"] = v.accounts["owner-device"]
	v.mu.Unlock()
	s.callers.byAddr[attacker].clearAt = c.now().Add(callerRefusals * refusalEvery)
	if u, err := s.Authenticate(from(attacker), "new-device"); err != nil || !u.IsOwner || len(waited) != 2 {
		t.Fatal(u, err, waited)
	}
}

func TestRepeatedRefusedTokenIsNotAskedAgainAndAgain(t *testing.T) {
	s, v, c := setup(t)
	ctx := from("203.0.113.7")
	for range 50 {
		if _, err := s.Authenticate(ctx, "stale"); !errors.Is(err, core.ErrUnauthorized) {
			t.Fatal(err)
		}
	}
	if n := v.calls.Load(); n != 2 {
		t.Fatalf("plex.tv was asked %d times", n)
	}
	c.add(refusedAgain)
	v.mu.Lock()
	v.accounts["stale"] = v.accounts["owner-device"]
	v.mu.Unlock()
	if u, err := s.Authenticate(ctx, "stale"); err != nil || !u.IsOwner {
		t.Fatal(u, err)
	}
	// Refused before and let in since: after a restart it is not held back.
	s.mu.Lock()
	clear(s.pos)
	s.mu.Unlock()
	if idle := store.BookkeepingIdle(s.db); idle != nil {
		<-idle
	}
	if !s.acceptedBefore(context.Background(), HashToken("stale")) {
		t.Fatal("an accepted token was not remembered")
	}
}

func TestRefusalsNeverHoldACheckLongerThanOneInterval(t *testing.T) {
	c := &callers{}
	now := time.Unix(1700000000, 0)
	for range 10 * callerRefusals {
		c.leave("a", c.join("a", now), true, now)
	}
	if d := c.spacing(c.join("a", now), now); d != refusalEvery {
		t.Fatalf("waits %v, want %v", d, refusalEvery)
	}
}

func TestWaitingTokenChecksHaveACeiling(t *testing.T) {
	c := &callers{}
	now := time.Unix(1700000000, 0)
	for i := range allChecks {
		if c.join(fmt.Sprint(i/callerWaiting), now) == nil {
			t.Fatal("turned away below the ceiling", i)
		}
	}
	if c.join("another", now) != nil {
		t.Fatal("waiting checks have no end")
	}
}

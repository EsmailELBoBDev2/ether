package usenet

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/usenet/nntptest"
)

// A provider that has accepted the login refuses further ones for a while, in words
// Ether may not know. What is signed in goes on, every read is served, and new
// connections come back when the provider takes them again.
func TestRefusedLoginLeavesTheSignedInConnections(t *testing.T) {
	for _, words := range []string{"Authentication failed", "Access denied for now", "All connection slots are in use"} {
		t.Run(words, func(t *testing.T) {
			srv := nntptest.Start(t, nntptest.Options{Username: "u", Password: "p"})
			for i := range 4 {
				addSeg(t, srv, fmt.Sprintf("%d@x", i), []byte("data"))
			}
			var refuse atomic.Bool
			var logins atomic.Int32
			srv.SetFault(func(cmd, arg string) nntptest.Fault {
				if cmd != "AUTHINFO" || !refuse.Load() {
					return nntptest.Fault{}
				}
				logins.Add(1)
				return nntptest.Fault{Code: 481, Text: words}
			})
			f := newFetcher(t, []config.UsenetProvider{srv.Provider("p", 4)}, Options{BackoffMin: DefaultBackoffMin, FailThreshold: DefaultFailThreshold})
			var ahead atomic.Int64
			f.pools[0].brk.now = func() time.Time { return time.Now().Add(time.Duration(ahead.Load())) }
			read := func(id string) error {
				ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
				defer cancel()
				for {
					_, err := f.Body(ctx, id, nil, core.PriorityLive)
					if err == nil {
						return nil
					}
					if ok, werr := f.WaitProviderBackoff(ctx, id, err); !ok || werr != nil {
						return fmt.Errorf("%w (%v)", err, werr)
					}
				}
			}
			four := func(when string) {
				t.Helper()
				var wg sync.WaitGroup
				for i := range 4 {
					wg.Go(func() {
						if err := read(fmt.Sprintf("%d@x", i)); err != nil {
							t.Errorf("%s: %v", when, err)
						}
					})
				}
				wg.Wait()
			}
			if err := read("0@x"); err != nil {
				t.Fatal(err)
			}
			refuse.Store(true)
			for range 5 {
				four("while logins are refused")
			}
			if st := statsFor(f, "p"); st.State == StateAuthFail {
				t.Fatalf("the provider is stopped: %+v", st)
			}
			if n := logins.Load(); n > 8 {
				t.Errorf("%d refused logins for 20 reads", n)
			}
			refuse.Store(false)
			ahead.Store(int64(time.Minute))
			four("after it")
			if st := statsFor(f, "p"); st.State != StateOK {
				t.Fatalf("after it: %+v", st)
			}
		})
	}
}

// Some providers lock an account for many refused logins. This one refuses for a whole
// day, and something wants a new connection every second.
func TestLoginRefusedForeverIsRarelyTried(t *testing.T) {
	for _, tc := range []struct {
		name           string
		accepted, open bool
		most           int
		wrongAfter     time.Duration // until it counts as a wrong password, 0 for never
	}{
		{"never accepted", false, false, 8, time.Nanosecond},
		{"accepted before, a connection is open", true, true, 105, 0},
		{"accepted before, none is open", true, false, 16, 10 * time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			start := time.Unix(1_800_000_000, 0)
			now, tries, wrongAt := start, 0, time.Duration(0)
			b := newBreaker(DefaultBackoffMin, DefaultBackoffMax, DefaultFailThreshold, func() time.Time { return now })
			b.hasHealthy = func() bool { return tc.open }
			if tc.accepted {
				b.loginAccepted()
			}
			refused := &ProtocolError{Cmd: "AUTHINFO PASS", Code: 481, Msg: "Authentication failed"}
			for ; now.Sub(start) < 24*time.Hour; now = now.Add(time.Second) {
				if b.authProbeDue() {
					tries++
					b.authFailure(refused)
				} else if probe, err := b.admit(); err == nil {
					tries++
					if _, wrong := b.loginRefused(probe, refused); wrong {
						wrongAt = now.Sub(start) + time.Nanosecond
					}
					if tc.open && b.idleAllowed() != nil {
						t.Fatal("the open connection may not be used")
					}
				}
			}
			t.Logf("%d logins in a day, a wrong password after %v", tries, wrongAt)
			if tries > tc.most || tries < 5 {
				t.Errorf("%d logins in a day", tries)
			}
			if (wrongAt == 0) != (tc.wrongAfter == 0) || wrongAt < tc.wrongAfter {
				t.Errorf("a wrong password after %v, want %v", wrongAt, tc.wrongAfter)
			}
			if err := b.allow(); err == nil || tc.wrongAfter > 0 != errors.Is(err, ErrProviderDisabled) {
				t.Errorf("at the end: %v", err)
			}
			b.success() // a signed-in connection says nothing about new logins
			if b.allow() == nil {
				t.Error("an open connection ended the rest")
			}
			if b.authDisabled() != nil {
				b.authRecovered()
			}
			now = now.Add(b.authMin)
			probe, err := b.admit()
			if err != nil {
				t.Fatal(err)
			}
			b.loginAccepted()
			b.connectOK(probe)
			if st, _, _, _ := b.state(); st != StateOK {
				t.Errorf("accepted again: %s", st)
			}
		})
	}
}

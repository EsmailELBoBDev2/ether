package newznab

import (
	"context"
	"testing"
	"testing/synctest"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/vault"
)

func TestKeepSearchDoesNotDelayPlay(t *testing.T) {
	for _, fallback := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			g := searchFlights{followAdmitted: true}
			gate := make(chan struct{})
			keep := core.WithKeepAdd(core.WithIndexerPurpose(t.Context(), core.IndexerPurposeConsole))
			go func() {
				g.run(keep, "query", nil, func(ctx context.Context) ([]core.Release, error) {
					// The first request was admitted but its fallback still needs a turn.
					if fallback {
						noteSearchAdmitted(ctx)
					}
					<-gate
					return nil, core.ErrBudgetExhausted
				})
			}()
			synctest.Wait()
			ran := false
			go func() {
				g.run(core.WithExplicitPlay(t.Context()), "query", nil, func(context.Context) ([]core.Release, error) { ran = true; return nil, nil })
			}()
			synctest.Wait()
			if !ran {
				t.Errorf("Play waited for keep search, fallback=%v", fallback)
			}
			close(gate)
		})
	}
}

type queuedKeepVault struct {
	testVault
	gate chan struct{}
}

func (v *queuedKeepVault) ByAlias(ctx context.Context, source, id string) (vault.Key, bool, error) {
	if core.KeepAdd(ctx) {
		<-v.gate
	}
	return v.testVault.ByAlias(ctx, source, id)
}

func TestKeepGrabYieldsToPlay(t *testing.T) {
	for _, fallback := range []bool{false, true} {
		v := &queuedKeepVault{gate: make(chan struct{})}
		r := core.Release{ID: "release", IndexerID: "idx1"}
		if _, err := v.Put(t.Context(), vault.PutRequest{Release: r, NZB: []byte("<nzb/>")}); err != nil {
			t.Fatal(err)
		}
		c := New(testConfig(""), nil, Options{Vault: v})
		f, _ := c.joinNZBFlight(core.WithKeepAdd(t.Context()), r.ID, r)
		// Model a grab between the first connection and its fallback turn.
		f.sent.Store(fallback)
		play, started := c.joinNZBFlight(core.WithExplicitPlay(t.Context()), r.ID, r)
		close(v.gate)
		<-f.done
		<-play.done
		if !started || play == f || play.err != nil || !play.cached {
			t.Errorf("Play grab fallback=%v started=%v err=%v", fallback, started, play.err)
		}
	}
}

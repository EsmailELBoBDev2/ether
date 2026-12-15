package newznab

import (
	"context"
	"testing"
	"testing/synctest"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/vault"
)

func TestKeepSearchDoesNotDelayPlay(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := searchFlights{followAdmitted: true}
		gate := make(chan struct{})
		keep := core.WithKeepAdd(core.WithIndexerPurpose(t.Context(), core.IndexerPurposeConsole))
		go func() {
			g.run(keep, "query", nil, func(context.Context) ([]core.Release, error) { <-gate; return nil, core.ErrBudgetExhausted })
		}()
		synctest.Wait()
		ran := false
		go func() {
			g.run(core.WithExplicitPlay(t.Context()), "query", nil, func(context.Context) ([]core.Release, error) { ran = true; return nil, nil })
		}()
		synctest.Wait()
		if !ran {
			t.Error("Play joined a queued keep search")
		}
		close(gate)
	})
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
	v := &queuedKeepVault{gate: make(chan struct{})}
	r := core.Release{ID: "release", IndexerID: "idx1"}
	if _, err := v.Put(t.Context(), vault.PutRequest{Release: r, NZB: []byte("<nzb/>")}); err != nil {
		t.Fatal(err)
	}
	c := New(testConfig(""), nil, Options{Vault: v})
	f, _ := c.joinNZBFlight(core.WithKeepAdd(t.Context()), r.ID, r)
	play, started := c.joinNZBFlight(core.WithExplicitPlay(t.Context()), r.ID, r)
	close(v.gate)
	<-f.done
	<-play.done
	if !started || !f.superseded || play.err != nil || !play.cached {
		t.Errorf("Play failed to take over queued grab: started=%v superseded=%v err=%v", started, f.superseded, play.err)
	}
}

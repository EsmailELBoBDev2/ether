package adapters

import (
	"context"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/pluginitems"
	"github.com/braedonsaunders/ether/internal/plugins"
)

func TestLiveSearchReportsNoPendingWithoutAnAvailableSlot(t *testing.T) {
	rec := pluginitems.KindRecord{PluginID: "fixture", KindKey: "music"}
	slots := make(chan struct{}, 1)
	slots <- struct{}{}
	c := &KindCatalog{mgr: &plugins.Manager{}, liveSems: map[string]chan struct{}{rec.PluginID: slots}}
	ctx, pending := core.WithSearchPending(t.Context())
	if refs := c.runLiveSearch(ctx, rec, pluginitems.SearchQuery{Query: "Lil Wayne", Limit: 12}); len(refs) != 0 {
		t.Fatalf("search with no slot returned %d items", len(refs))
	}
	if pending.Pending() || len(c.liveCalls) != 0 {
		t.Fatal("unadmitted live search reported pending work")
	}
}

// Jellyfin, Emby and Plex never re-ask a pending search, so a fast plugin
// live search is waited for within the plugin's budget; without the flag
// (Vela, DLNA) the search still answers from the local store at once, and a
// cancelled request never waits.
func TestLiveSearchWaitsForAFastPluginWhenTheClientCannotReAsk(t *testing.T) {
	rec := pluginitems.KindRecord{PluginID: "fixture", KindKey: "adult"}
	plan := pluginitems.SearchQuery{Query: "367470", Limit: 25}
	key := liveSearchKey{pluginID: rec.PluginID, kindKey: rec.KindKey, query: "367470", limit: 25}
	want := []core.ItemRef{"scene_1"}
	inflight := func(after time.Duration) (*KindCatalog, *liveSearchCall) {
		call := &liveSearchCall{done: make(chan struct{}), running: make(chan struct{}), started: time.Now()}
		close(call.running)
		c := &KindCatalog{
			mgr:               &plugins.Manager{},
			liveSems:          map[string]chan struct{}{},
			liveCalls:         map[liveSearchKey]*liveSearchCall{key: call},
			liveSearchTimeout: 2 * time.Second,
		}
		go func() {
			time.Sleep(after)
			call.refs = want
			close(call.done)
		}()
		return c, call
	}

	c, _ := inflight(50 * time.Millisecond)
	ctx, pending := core.WithSearchPending(core.WithSearchWaitsForLive(t.Context()))
	if refs := c.runLiveSearch(ctx, rec, plan); len(refs) != 1 || pending.Pending() {
		t.Fatalf("waiting client got refs=%v pending=%v", refs, pending.Pending())
	}

	c, call := inflight(50 * time.Millisecond)
	ctx, pending = core.WithSearchPending(t.Context())
	if refs := c.runLiveSearch(ctx, rec, plan); len(refs) != 0 || !pending.Pending() {
		t.Fatalf("re-asking client waited: refs=%v pending=%v", refs, pending.Pending())
	}
	<-call.done

	c, call = inflight(time.Second)
	cancelled, cancel := context.WithCancel(core.WithSearchWaitsForLive(t.Context()))
	cancel()
	ctx, _ = core.WithSearchPending(cancelled)
	start := time.Now()
	if refs := c.runLiveSearch(ctx, rec, plan); len(refs) != 0 || time.Since(start) > 500*time.Millisecond {
		t.Fatalf("cancelled search waited %v for refs=%v", time.Since(start), refs)
	}
	<-call.done
}

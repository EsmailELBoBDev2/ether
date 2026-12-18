package catalog

import (
	"sync/atomic"

	"github.com/braedonsaunders/ether/internal/clusterbus"
)

// catalogueWriteGeneration is the stamp used by catalogue caches. While a
// shared database listener is disconnected, every read gets a fresh stamp
// because a peer may have written without this process hearing about it.
type catalogueWriteGeneration struct {
	atomic.Uint64
	connected atomic.Pointer[func() bool]
}

func (g *catalogueWriteGeneration) Load() uint64 {
	if connected := g.connected.Load(); connected != nil && !(*connected)() {
		// Reserve a stamp that a connected read can never reuse, even
		// if this read lands between resync and listener readiness.
		return g.Add(2) - 1
	}
	return g.Uint64.Load()
}

func (g *catalogueWriteGeneration) following() bool {
	connected := g.connected.Load()
	return connected != nil && (*connected)()
}

// FollowCatalogueChanges ages the same generation as local writes on each
// committed database notification and after each listener reconnect.
func (c *Catalog) FollowCatalogueChanges(bus clusterbus.Bus, connected func() bool) func() {
	disconnected := func() bool { return false }
	c.writeGen.connected.Store(&disconnected)
	invalidate := func([]byte) { c.writeGen.Add(1) }
	changed := bus.Subscribe("catalog-tallies", invalidate)
	resync := bus.Subscribe(clusterbus.TopicResync, invalidate)
	c.writeGen.Add(1)
	c.writeGen.connected.Store(&connected)
	return func() {
		c.writeGen.connected.Store(&disconnected)
		changed()
		resync()
	}
}

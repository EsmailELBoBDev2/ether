package catalog

import (
	"context"
	"sync"
	"sync/atomic"

	"github.com/braedonsaunders/ether/internal/clusterbus"
	"github.com/braedonsaunders/ether/internal/frontend/kit/reqmemo"
)

// catalogueWriteGeneration is the stamp shared by local and distributed
// catalogue caches. Reading it never changes the stamp.
type catalogueWriteGeneration struct {
	atomic.Uint64
	connected  atomic.Pointer[func() bool]
	revisionMu sync.Mutex
	revision   int64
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
	disconnect := bus.Subscribe(clusterbus.TopicDisconnected, invalidate)
	c.writeGen.Add(1)
	c.writeGen.connected.Store(&connected)
	return func() {
		c.writeGen.connected.Store(&disconnected)
		changed()
		resync()
		disconnect()
	}
}

// PrepareCatalogueRequest reads the shared commit revision before a request
// can consult local catalogue caches, only when the listener is disconnected.
func (c *Catalog) PrepareCatalogueRequest(ctx context.Context) (context.Context, error) {
	if c.writeGen.connected.Load() == nil || c.writeGen.following() {
		return ctx, nil
	}
	if !reqmemo.Active(ctx) {
		ctx = reqmemo.With(ctx)
	}
	err := c.writeGen.refreshRevision(ctx, func() (int64, error) {
		var revision int64
		err := c.db.QueryRowContext(ctx, "SELECT revision FROM catalog_commit_revision WHERE id=1").Scan(&revision)
		return revision, err
	})
	return ctx, err
}

func (g *catalogueWriteGeneration) refreshRevision(ctx context.Context, read func() (int64, error)) error {
	_, err := reqmemo.Snapshot(reqmemo.WithPageSnapshot(ctx), "catalogue-commit-revision", func() (int64, error) {
		revision, err := read()
		if err != nil {
			return 0, err
		}
		g.revisionMu.Lock()
		defer g.revisionMu.Unlock()
		// Concurrent requests may finish their reads in reverse order.
		if revision > g.revision {
			g.Add(1)
			g.revision = revision
		}
		return revision, nil
	})
	return err
}

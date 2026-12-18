package catalog

import (
	"context"
	"sync"
	"sync/atomic"

	"github.com/braedonsaunders/ether/internal/clusterbus"
	"github.com/braedonsaunders/ether/internal/frontend/kit/reqmemo"
	"github.com/braedonsaunders/ether/internal/store"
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
	wake := make(chan struct{}, 1)
	done := make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	invalidate := func([]byte) { c.writeGen.Add(1) }
	committed := func(payload []byte) {
		invalidate(payload)
		select {
		case wake <- struct{}{}:
		default:
		}
	}
	changed := bus.Subscribe("catalog-tallies", committed)
	resync := bus.Subscribe(clusterbus.TopicResync, committed)
	disconnect := bus.Subscribe(clusterbus.TopicDisconnected, invalidate)
	if c.db != nil && store.DialectOf(c.db) == store.Postgres {
		go c.foldCatalogueCommits(ctx, wake, done)
		select {
		case wake <- struct{}{}:
		default:
		}
	} else {
		close(done)
	}
	c.writeGen.Add(1)
	c.writeGen.connected.Store(&connected)
	return func() {
		c.writeGen.connected.Store(&disconnected)
		changed()
		resync()
		disconnect()
		cancel()
		<-done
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
		err := c.db.QueryRowContext(ctx, catalogueCommitRevisionSQL).Scan(&revision)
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

// The counter and pending markers are read in one MVCC snapshot. Moving
// markers into the counter does not change the observed revision, and
// readers see committed writes even if every listener is disconnected.
const catalogueCommitRevisionSQL = `SELECT revision + (SELECT COUNT(*) FROM catalog_commit_pending)
	FROM catalog_commit_revision WHERE id=1`

const foldCatalogueCommitSQL = `
WITH claimed AS (
	SELECT xid FROM catalog_commit_pending ORDER BY xid LIMIT ? FOR UPDATE SKIP LOCKED
), drained AS (
	DELETE FROM catalog_commit_pending p USING claimed c WHERE p.xid=c.xid RETURNING p.xid
), batch AS (
	SELECT COUNT(*) AS n FROM drained
), bumped AS (
	UPDATE catalog_commit_revision SET revision=revision+batch.n
	FROM batch WHERE id=1 AND batch.n>0 RETURNING batch.n
)
SELECT COALESCE((SELECT n FROM bumped),0)`

// foldCatalogueCommits runs only after a commit notification or resync.
// Each batch is a short, independent PostgreSQL autocommit statement.
func (c *Catalog) foldCatalogueCommits(ctx context.Context, wake <-chan struct{}, done chan<- struct{}) {
	defer close(done)
	const batchLimit = 512
	db := store.BackgroundDB(c.db)
	for {
		select {
		case <-ctx.Done():
			return
		case <-wake:
			for ctx.Err() == nil {
				var count int
				err := db.QueryRowContext(ctx, foldCatalogueCommitSQL, batchLimit).Scan(&count)
				if err != nil && ctx.Err() == nil {
					c.log.Warn("catalog: fold commit revisions", "err", err)
				}
				if err != nil || count < batchLimit {
					break
				}
			}
		}
	}
}

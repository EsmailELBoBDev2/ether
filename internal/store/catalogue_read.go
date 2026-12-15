package store

import (
	"container/list"
	"context"
	"database/sql"
	"sync"
)

type catalogueReadGateKey struct{}
type bulkCatalogueReadKey struct{}

// CatalogueReadGate orders checkouts on one SQLite catalogue pool. Waiting
// bulk statements get a guaranteed share of released slots. Interactive
// statements have priority above that share and keep capacity bulk cannot use.
type CatalogueReadGate struct {
	db          *sql.DB
	mu          sync.Mutex
	free        int
	bulkInUse   int
	bulkShare   int
	bulkLimit   int
	interactive list.List
	bulk        list.List
}

func NewCatalogueReadGate(db *sql.DB) *CatalogueReadGate {
	capacity := db.Stats().MaxOpenConnections
	return &CatalogueReadGate{
		db:   db,
		free: capacity,
		// At 16 readers, bulk gets six under contention and can borrow
		// four more. Leave the other six available to interactive work.
		bulkShare: max(1, 3*capacity/8),
		bulkLimit: max(1, 5*capacity/8),
	}
}

func (g *CatalogueReadGate) Context(ctx context.Context) context.Context {
	return context.WithValue(ctx, catalogueReadGateKey{}, g)
}

func WithBulkCatalogueRead(ctx context.Context) context.Context {
	return context.WithValue(ctx, bulkCatalogueReadKey{}, true)
}

func BulkCatalogueRead(ctx context.Context) bool {
	bulk, _ := ctx.Value(bulkCatalogueReadKey{}).(bool)
	return bulk
}

func catalogueReadGate(ctx context.Context, db *sql.DB) *CatalogueReadGate {
	g, _ := ctx.Value(catalogueReadGateKey{}).(*CatalogueReadGate)
	if g != nil && g.db == db {
		return g
	}
	return nil
}

func (g *CatalogueReadGate) acquire(ctx context.Context, bulk bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	g.mu.Lock()
	if g.free > 0 && (!bulk || g.bulkInUse < g.bulkLimit) {
		g.takeLocked(bulk)
		g.mu.Unlock()
		return nil
	}
	queue := &g.interactive
	if bulk {
		queue = &g.bulk
	}
	ready := make(chan struct{})
	waiter := queue.PushBack(ready)
	g.mu.Unlock()

	select {
	case <-ready:
		return nil
	case <-ctx.Done():
		g.mu.Lock()
		defer g.mu.Unlock()
		select {
		case <-ready:
			// Release handed us the slot concurrently with cancellation.
			g.releaseLocked(bulk)
		default:
			queue.Remove(waiter)
		}
		return ctx.Err()
	}
}

func (g *CatalogueReadGate) takeLocked(bulk bool) {
	g.free--
	if bulk {
		g.bulkInUse++
	}
}

func (g *CatalogueReadGate) release(bulk bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.releaseLocked(bulk)
}

func (g *CatalogueReadGate) releaseLocked(bulk bool) {
	g.free++
	if bulk {
		g.bulkInUse--
	}
	// Refill the bulk share first. Above it, offer each slot to interactive
	// readers before letting bulk borrow it up to the limit.
	queue := &g.interactive
	serveBulk := g.bulk.Len() > 0 && g.bulkInUse < g.bulkLimit &&
		(g.bulkInUse < g.bulkShare || queue.Len() == 0)
	if serveBulk {
		queue = &g.bulk
	}
	if waiter := queue.Front(); waiter != nil {
		g.takeLocked(serveBulk)
		close(queue.Remove(waiter).(chan struct{}))
	}
}

package store

import (
	"container/list"
	"context"
	"database/sql"
	"sync"
)

type catalogueReadGateKey struct{}
type bulkCatalogueReadKey struct{}

// CatalogueReadGate orders checkouts on one SQLite catalogue pool. Bulk
// statements can use every idle reader, but a released slot goes to an
// interactive waiter first.
type CatalogueReadGate struct {
	db          *sql.DB
	mu          sync.Mutex
	free        int
	interactive list.List
	bulk        list.List
}

func NewCatalogueReadGate(db *sql.DB) *CatalogueReadGate {
	return &CatalogueReadGate{db: db, free: db.Stats().MaxOpenConnections}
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

func (g *CatalogueReadGate) acquire(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	g.mu.Lock()
	if g.free > 0 {
		g.free--
		g.mu.Unlock()
		return nil
	}
	queue := &g.interactive
	if BulkCatalogueRead(ctx) {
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
			g.releaseLocked()
		default:
			queue.Remove(waiter)
		}
		return ctx.Err()
	}
}

func (g *CatalogueReadGate) release() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.releaseLocked()
}

func (g *CatalogueReadGate) releaseLocked() {
	for _, queue := range []*list.List{&g.interactive, &g.bulk} {
		if waiter := queue.Front(); waiter != nil {
			close(queue.Remove(waiter).(chan struct{}))
			return
		}
	}
	g.free++
}

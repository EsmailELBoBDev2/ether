package catalog

import (
	"context"
	"errors"
	"testing"

	"github.com/braedonsaunders/ether/internal/store"
)

// A sync's write retries every abort until it commits; other writers give
// up after catalogWriteAttempts aborts in a row.
func TestSyncWriteRetriesEveryAbort(t *testing.T) {
	c := newChunkTestCatalog(t)
	if store.DialectOf(c.db) != store.Postgres {
		t.Skip("SQLite admits one writer at a time: nothing aborts")
	}
	aborts := 3 * catalogWriteAttempts
	write := func(left *int) func(context.Context) error {
		return func(context.Context) error {
			if *left > 0 {
				*left--
				return errTitleInsertRaced
			}
			return nil
		}
	}
	left := aborts
	if err := c.retryCatalogWrite(t.Context(), write(&left)); !errors.Is(err, errTitleInsertRaced) || left != aborts-catalogWriteAttempts {
		t.Fatalf("ordinary write: %v after %d attempts, want the abort after %d", err, aborts-left, catalogWriteAttempts)
	}
	left = aborts
	if err := c.retryCatalogWrite(untilWritten(t.Context()), write(&left)); err != nil || left != 0 {
		t.Fatalf("sync write: %v with %d aborts left", err, left)
	}
}

// A provider budget ends the fetch, never the catalogue write that stores
// what it fetched; the context the budget was set on still ends both.
func TestProviderBudgetLeavesCatalogueWrites(t *testing.T) {
	c := newChunkTestCatalog(t)
	parent, cancelParent := context.WithCancel(t.Context())
	defer cancelParent()
	spent, stop := withProviderBudget(parent, 0)
	defer stop()
	<-spent.Done()
	if err := c.retryCatalogWrite(spent, func(ctx context.Context) error { return ctx.Err() }); err != nil {
		t.Fatalf("write under a spent provider budget: %v", err)
	}
	cancelParent()
	if err := c.retryCatalogWrite(spent, func(ctx context.Context) error { return ctx.Err() }); !errors.Is(err, context.Canceled) {
		t.Fatalf("write after its parent ended: %v, want canceled", err)
	}
}

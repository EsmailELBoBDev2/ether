package catalog

import (
	"testing"

	"github.com/braedonsaunders/ether/internal/store"
)

// A query names a lost index again as soon as its repair has committed, and not
// before: the repair is only queued when RepairMissingIndexes returns.
func TestTitleIndexHintReturnsWithItsRepair(t *testing.T) {
	ctx := t.Context()
	c := newChunkTestCatalog(t)
	if store.DialectOf(c.db) != store.SQLite {
		t.Skip("PostgreSQL takes no hints")
	}
	if _, err := c.db.ExecContext(ctx, `DROP INDEX `+titleChildrenIndex); err != nil {
		t.Fatal(err)
	}
	// The next start finds it missing.
	c.titleIndexesMissing.Store(&map[string]bool{})
	if err := c.LoadTitleIndexes(ctx); err != nil {
		t.Fatal(err)
	}
	if n, err := store.RepairMissingIndexes(ctx, c.db, nil); err != nil || n == 0 {
		t.Fatalf("the repair queued %d indexes, %v", n, err)
	}
	if hint := c.indexedBy(titleChildrenIndex); hint != "" {
		t.Fatalf("a query names the index before it is there: %q", hint)
	}
	if err := store.DrainOnlineWork(ctx, c.db); err != nil {
		t.Fatal(err)
	}
	if hint := c.indexedBy(titleChildrenIndex); hint == "" {
		t.Fatal("no query names the index after its repair")
	}
}

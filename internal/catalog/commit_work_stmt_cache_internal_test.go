package catalog

import (
	"context"
	"testing"

	"github.com/braedonsaunders/ether/internal/store"

	// Their triggers on catalog_titles compile into the title upsert too.
	// A package that adds one belongs here.
	_ "github.com/braedonsaunders/ether/internal/localmedia"
	_ "github.com/braedonsaunders/ether/internal/networkindex"
	_ "github.com/braedonsaunders/ether/internal/viewerpolicy"
)

// The search and rating maintenance runs at commit from these queues
// (store.SQLiteCommitWork) instead of inside the title statements, so the
// title upsert fits a connection's statement cache beside a title's other
// statements. A trigger added to catalog_titles compiles into the upsert;
// this holds the headroom that is left, in bytes.
func TestCommitWorkQueuesKeepTitleUpsertInStmtCache(t *testing.T) {
	ctx := context.Background()
	db, err := store.OpenMemory(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if store.DialectOf(db) != store.SQLite {
		t.Skip("SQLite statement cache")
	}
	// The TEMP queues belong to the connection: ask on one, and give it
	// back before measuring, as an in-memory store has only the one.
	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// The durable queues the persistent triggers write, and each
	// connection's own copies that the commit work drains.
	for _, table := range []struct{ schema, name string }{
		{"main", "catalog_search_pending"},
		{"main", "catalog_rating_pending"},
		{"temp", "catalog_search_queued"},
		{"temp", "catalog_rating_queued"},
		{"temp", "catalog_rating_due"},
	} {
		var found bool
		if err := conn.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM `+table.schema+`.sqlite_schema WHERE type='table' AND name=?)`,
			table.name).Scan(&found); err != nil {
			t.Fatal(err)
		}
		if !found {
			t.Errorf("%s.%s does not exist on a writer connection", table.schema, table.name)
		}
	}
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}

	// The server measured the upsert at 1,868 KiB with the maintenance in
	// the trigger bodies and 1,672 KiB without. This test binary links
	// fewer of the packages that add triggers (those that build on the
	// catalogue cannot link into its tests) and measures about 1,400 KiB,
	// so it keeps half a mebibyte free: what the server's upsert has left
	// for a title's other statements is then about a quarter. The air-date
	// UPDATE alone is 550 KiB, and is prepared only for a row it changes.
	const headroom = 512 << 10
	size, err := store.SQLitePreparedBytes(ctx, db, titleUpsertSQL(false))
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("title upsert: %d KiB of a %d KiB statement cache", size>>10, store.SQLiteStatementCacheBytes>>10)
	if size+headroom > store.SQLiteStatementCacheBytes {
		t.Fatalf("title upsert prepares to %d KiB; with %d KiB of headroom it no longer fits the %d KiB statement cache",
			size>>10, headroom>>10, store.SQLiteStatementCacheBytes>>10)
	}
}

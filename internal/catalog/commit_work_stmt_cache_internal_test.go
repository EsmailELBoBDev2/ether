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
		{"main", "catalog_season_sort_pending"},
		{"temp", "catalog_season_sort_pending_queued"},
		{"main", "catalog_show_added_pending"},
		{"temp", "catalog_show_added_pending_queued"},
		{"main", "catalog_episode_show_sort_pending"},
		{"temp", "catalog_episode_show_sort_pending_queued"},
		{"main", "catalog_episode_library_parent_pending"},
		{"temp", "catalog_episode_library_parent_pending_queued"},
		{"main", "catalog_tally_unaired_title_delta"},
		{"temp", "catalog_tally_unaired_title_delta_queued"},
		{"main", "catalog_tally_pending_title_delta"},
		{"temp", "catalog_tally_pending_title_delta_queued"},
		{"main", "network_index_title_pending"},
		{"temp", "network_index_title_pending_queued"},
		{"main", "local_plex_parts_title_pending"},
		{"temp", "local_plex_parts_title_pending_queued"},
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

	// The server measured the upsert at 1,868 KiB with the search and
	// rating maintenance in the trigger bodies and 1,662 KiB without. With
	// the season and series dates, the episodes' series sort title, the
	// network memberships, the mixed-library ranks and the local file Parts
	// queued as well (title_queues.go and its siblings) it measures 1,056
	// KiB, and this test binary 1,060 KiB. Keeping 896 KiB free holds the
	// upsert near half the cache: a title's other statements, the air-date
	// UPDATE among them, stay prepared beside it from chunk to chunk.
	const headroom = 896 << 10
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

package newznab

import (
	"testing"

	"github.com/braedonsaunders/ether/internal/store"
)

// The download record's table comes in one version with the indexes its
// reads use: one indexer's records newest first, and no index by release.
func TestFetchRecordSchema(t *testing.T) {
	ctx := t.Context()
	db := store.OpenTest(t)
	indexQuery := `SELECT count(*) FROM sqlite_master WHERE type='index' AND name=?`
	if store.DialectOf(db) == store.Postgres {
		indexQuery = `SELECT count(*) FROM pg_indexes WHERE indexname=?`
	}
	for name, want := range map[string]int{"newznab_fetches_indexer": 1, "newznab_fetches_release": 0} {
		var n int
		if err := db.QueryRowContext(ctx, indexQuery, name).Scan(&n); err != nil || n != want {
			t.Fatalf("index %s: %d (%v), want %d", name, n, err, want)
		}
	}
	var version int
	if err := db.QueryRowContext(ctx, `SELECT max(version) FROM schema_migrations WHERE component='newznab_fetches'`).Scan(&version); err != nil || version != 1 {
		t.Fatalf("recorded version %d (%v), want 1", version, err)
	}
}

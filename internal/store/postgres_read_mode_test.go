package store

import (
	"context"
	"testing"
)

func TestPostgresReadCanBeReplayed(t *testing.T) {
	for _, test := range []struct {
		name, query string
		want        bool
	}{
		{"plain query", "SELECT key FROM catalog_titles WHERE key=?", true},
		{"CTE query", "WITH selected AS (SELECT key FROM catalog_titles) SELECT key FROM selected", true},
		{"collection count", "SELECT COUNT(*) FROM collections_members", true},
		{"trailing terminator", "SELECT k FROM t; -- a single statement", true},
		{"literal semicolon", "SELECT ';' FROM t", true},
		{"mixed statements", "SELECT k FROM t; SELECT k FROM t", false},
		{"row-returning update", "UPDATE items SET title='new' RETURNING key", false},
		{"writable CTE", "WITH changed AS (DELETE FROM items RETURNING key) SELECT key FROM changed", false},
		{"table creation", "SELECT key INTO snapshot FROM items", false},
		{"row lock", "SELECT key FROM items FOR NO KEY UPDATE", false},
		{"sequence", `SELECT pg_catalog."nextval"('seq') FROM items`, false},
		{"session setting", "SELECT set_config('work_mem','20MB',false) FROM items", false},
		{"advisory lock", "SELECT pg_try_advisory_lock(key) FROM items", false},
		{"maintenance function", "SELECT collections_release_fold(100) FROM items", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := retryablePostgresRead(t.Context(), test.query); got != test.want {
				t.Errorf("retry=%t, want %t", got, test.want)
			}
		})
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if retryablePostgresRead(ctx, "SELECT key FROM catalog_titles") {
		t.Fatal("a cancelled read can be replayed")
	}
}

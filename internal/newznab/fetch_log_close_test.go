package newznab

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/store"
)

func fetchLogIdle(l *fetchLog) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.idle == nil
}

func countFetchRows(t *testing.T, db *sql.DB) int {
	t.Helper()
	var n int
	if err := db.QueryRowContext(t.Context(), `SELECT count(*) FROM newznab_fetches`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// Closing the fetch record waits for its writer until the deadline, then
// cancels the write in progress (and its retries), counts what was not
// written as dropped, and returns only once the writer has stopped or a
// short grace has passed.
func TestFetchLogCloseCancelsWriter(t *testing.T) {
	if os.Getenv(store.TestPostgresEnv) != "" {
		t.Skip("background admission holds writers on SQLite only")
	}
	for _, tc := range []struct {
		name    string
		records int
		blocked bool
	}{
		{"idle", 0, false},
		{"written before the deadline", 3, false},
		{"blocked write cancelled at the deadline", 3, true},
		{"several batches cancelled", fetchLogBatch + 8, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			db, err := store.OpenPath(ctx, filepath.Join(t.TempDir(), "ether.db"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { db.Close() })
			var held []func()
			if tc.blocked {
				for range 2 { // every background slot taken: the writer waits for admission
					release, err := store.BackgroundWrite(ctx, db)
					if err != nil {
						t.Fatal(err)
					}
					held = append(held, release)
				}
			}
			t.Cleanup(func() {
				for _, release := range held {
					release()
				}
			})
			l := &fetchLog{}
			for i := range tc.records {
				l.add(db, fetchLogItem{rec: &fetchRecord{id: fmt.Sprint("x", i), requests: 1, outcome: FetchDownloaded}})
			}
			var deadline chan time.Time // nil: no deadline, wait for the writer
			if tc.blocked {
				deadline = make(chan time.Time)
				close(deadline)
			}
			l.close(deadline)
			if !fetchLogIdle(l) {
				t.Fatal("the fetch record writer is still running after close")
			}
			want, dropped := tc.records, 0
			if tc.blocked {
				want, dropped = 0, tc.records
			}
			if got := countFetchRows(t, db); got != want || int(l.dropped.Load()) != dropped {
				t.Fatalf("rows %d dropped %d, want %d and %d", got, l.dropped.Load(), want, dropped)
			}
			l.add(db, fetchLogItem{rec: &fetchRecord{id: "late", requests: 1, outcome: FetchDownloaded}})
			if int(l.dropped.Load()) != dropped+1 {
				t.Fatal("a record added after close was not dropped")
			}
		})
	}
}

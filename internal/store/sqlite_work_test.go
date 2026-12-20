package store

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

// openWorkTest opens a database file with work accounting and a schema of
// a few hundred pages, like a server's, and a table of rows to read.
func openWorkTest(t *testing.T) (string, *sql.DB) {
	t.Helper()
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "work.db")
	stop := AccountSQLiteWork(path)
	t.Cleanup(stop)
	db, err := OpenPath(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	var columns strings.Builder
	for c := range 8 {
		fmt.Fprintf(&columns, "padding_column_with_a_long_name_%d TEXT, ", c)
	}
	for i := range 300 {
		if _, err := db.ExecContext(ctx, fmt.Sprintf(`CREATE TABLE work_pad_%d(%s id INTEGER PRIMARY KEY)`, i, columns.String())); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.ExecContext(ctx, `CREATE TABLE work_rows(id INTEGER PRIMARY KEY, v TEXT)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i < 2000)
		INSERT INTO work_rows(id, v) SELECT i, printf('%0200d', i) FROM n`); err != nil {
		t.Fatal(err)
	}
	return path, db
}

// Another connection's schema change makes every connection read the whole
// schema again. That is not the work of whichever statement happens to run
// next on each of them, which depends on timing.
func TestSQLiteWorkLeavesOutSchemaReloads(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), poolTestGuard)
	defer cancel()
	path, db := openWorkTest(t)
	reader, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	other, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	// Each lookup is a statement the connection has not prepared: a cached
	// one prepares again after a schema change, which is its own work.
	cost := func(q string) int64 {
		var v string
		if err := reader.QueryRowContext(ctx, q, 7).Scan(&v); err != nil {
			t.Fatal(err)
		}
		return SQLiteWork(path)[q].Pages
	}
	cost(`SELECT v FROM work_rows WHERE id=? -- warm`)
	want := cost(`SELECT v FROM work_rows WHERE id=? -- before`)
	if _, err := other.ExecContext(ctx, `CREATE TABLE work_later(x)`); err != nil {
		t.Fatal(err)
	}
	if got := cost(`SELECT v FROM work_rows WHERE id=? -- after`); got != want {
		t.Fatalf("a lookup after another connection's schema change was charged %d pages, %d before it", got, want)
	}
}

// A statement closed after its pinned checkout finished on that checkout.
// What it read is its own work, not the next checkout's first statement's.
func TestSQLiteWorkCountsStatementsClosedLate(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), poolTestGuard)
	defer cancel()
	path, db := openWorkTest(t)
	const scan = `SELECT COUNT(*) FROM work_rows WHERE v <> ''`
	const next = `SELECT 7`
	var got int
	if err := db.QueryRowContext(ctx, scan).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRowContext(ctx, next).Scan(&got); err != nil {
		t.Fatal(err)
	}
	scanPages, nextPages := SQLiteWork(path)[scan].Pages, SQLiteWork(path)[next].Pages
	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	stmt, err := conn.PrepareContext(ctx, scan)
	if err != nil {
		t.Fatal(err)
	}
	if err := stmt.QueryRowContext(ctx).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	if err := stmt.Close(); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRowContext(ctx, next).Scan(&got); err != nil {
		t.Fatal(err)
	}
	work := SQLiteWork(path)
	if work[next].Pages-nextPages > nextPages {
		t.Fatalf("the next checkout's first statement was charged %d pages, %d on its own", work[next].Pages-nextPages, nextPages)
	}
	if work[scan].Pages-scanPages != scanPages {
		t.Fatalf("the statement closed late was charged %d pages, %d when it closed on time", work[scan].Pages-scanPages, scanPages)
	}
}

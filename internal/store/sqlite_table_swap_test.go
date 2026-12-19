package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"
	"time"
)

const swapRankRows = 25_000 // above analyzeCopyRows: swapped, not indexed in place

// swapRankRegistry registers a large derived WITHOUT ROWID table like
// catalog_person_title_rank: kept by a trigger on another table, read by a
// view, with one named index that the next migration replaces.
func swapRankRegistry(t *testing.T) string {
	t.Helper()
	onlineTestRegistry(t)
	Register("swaprank", 1, `
		CREATE TABLE swaprank(key INTEGER NOT NULL, person INTEGER NOT NULL, type TEXT NOT NULL, pop REAL NOT NULL, PRIMARY KEY(key, person)) WITHOUT ROWID;
		CREATE INDEX swaprank_top ON swaprank(person, pop DESC, key, type);
		CREATE TABLE swaprank_credits(id INTEGER PRIMARY KEY, key INTEGER NOT NULL, person INTEGER NOT NULL);
		CREATE TRIGGER swaprank_credit_insert AFTER INSERT ON swaprank_credits BEGIN
			INSERT INTO swaprank(key, person, type, pop) VALUES(new.key, new.person, 'movie', 1.5)
				ON CONFLICT(key, person) DO NOTHING;
		END;
		CREATE VIEW swaprank_view AS SELECT r.person, r.key AS canonical_key FROM swaprank r;
		CREATE TABLE swaprank_shadow(key INTEGER NOT NULL, person INTEGER NOT NULL, type TEXT NOT NULL, pop REAL NOT NULL, PRIMARY KEY(key, person));`)
	path := releasedDatabase(t, fmt.Sprintf(`
		WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<%d)
		INSERT INTO swaprank(key, person, type, pop) SELECT i, i%%701, CASE i%%2 WHEN 0 THEN 'movie' ELSE 'show' END, (i*37)%%1000/10.0 FROM n;
		INSERT INTO swaprank_shadow SELECT * FROM swaprank;
		ANALYZE;`, swapRankRows))
	Register("swaprank", 2, `
		CREATE INDEX swaprank_order ON swaprank(person, type, pop DESC, key);
		DROP INDEX swaprank_top;`)
	RegisterSQLiteIndexSwap("swaprank", 2)
	return path
}

// swapRankWrite changes the table the way clients do, directly and through
// the trigger on the other table, and the shadow the same way.
func swapRankWrite(t *testing.T, db *sql.DB, n int) {
	t.Helper()
	ctx := context.Background()
	key := n*997%swapRankRows + 1
	statements := []string{
		fmt.Sprintf(`UPDATE %%s SET pop=pop+1, type='episode' WHERE key=%d`, key),
		fmt.Sprintf(`DELETE FROM %%s WHERE key=%d`, (key+5)%swapRankRows+1),
		fmt.Sprintf(`INSERT INTO %%s(key, person, type, pop) VALUES(%d, 9001, 'show', 2.5) ON CONFLICT(key, person) DO UPDATE SET pop=excluded.pop`, swapRankRows+n),
	}
	for _, statement := range statements {
		for _, table := range []string{"swaprank", "swaprank_shadow"} {
			if _, err := db.ExecContext(ctx, fmt.Sprintf(statement, table)); err != nil {
				t.Fatalf("client write: %v", err)
			}
		}
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO swaprank_credits(key, person) VALUES(?, 4242)`, key); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO swaprank_shadow(key, person, type, pop) VALUES(?, 4242, 'movie', 1.5) ON CONFLICT DO NOTHING`, key); err != nil {
		t.Fatal(err)
	}
}

func wantSwapRankEqualsShadow(t *testing.T, db *sql.DB) {
	t.Helper()
	for _, query := range []string{
		`SELECT COUNT(*) FROM (SELECT * FROM swaprank EXCEPT SELECT * FROM swaprank_shadow)`,
		`SELECT COUNT(*) FROM (SELECT * FROM swaprank_shadow EXCEPT SELECT * FROM swaprank)`,
	} {
		if n := onlineCount(t, db, query); n != 0 {
			t.Errorf("the table and what clients wrote differ by %d rows (%s)", n, query)
		}
	}
}

// The table is rebuilt beside itself in bounded turns while clients write,
// across a restart, and ends with the migration's index, its statistics, its
// trigger and view still pointing at it, and nothing of the swap left.
func TestOnlineIndexSwapRebuildsLargeTable(t *testing.T) {
	ctx := context.Background()
	path := swapRankRegistry(t)
	viewSQL := ""

	db, err := openOnline(path)
	if err != nil {
		t.Fatal(err)
	}
	viewSQL = onlineSchemaSQL(t, db, "view", "swaprank_view")
	triggerSQL := onlineSchemaSQL(t, db, "trigger", "swaprank_credit_insert")
	if status := OnlineUpgrade(ctx, db); status.Steps != 1 {
		t.Fatalf("after the open the upgrade is %+v, want the index migration left", status)
	}
	report := func(name string, err error) { t.Errorf("resume %s: %v", name, err) }
	if !resumeOnlineSources(ctx, db, report) {
		t.Fatal("the upgrade was not resumed")
	}
	// A few turns, a client write after each, then the server stops.
	turns, writes := 0, 0
	for ; turns < 3; turns++ {
		if key, err := onlineTurn(db, time.Now()); key == "" || err != nil {
			t.Fatalf("turn %d ran %q: %v", turns, key, err)
		}
		writes++
		swapRankWrite(t, db, writes)
	}
	if !tableExists(t, db, "swaprank_swap") {
		t.Fatal("the swap did not begin")
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	db = mustOpenOnline(t, path)
	if !resumeOnlineSources(ctx, db, report) {
		t.Fatal("the upgrade was not resumed after the restart")
	}
	for {
		key, err := onlineTurn(db, time.Now())
		if err != nil {
			t.Fatalf("%s: %v", key, err)
		}
		if key == "" {
			break
		}
		turns++
		writes++
		swapRankWrite(t, db, writes)
	}
	if status := OnlineUpgrade(ctx, db); status.Pending() || status.Done != 1 {
		t.Fatalf("the upgrade ended at %+v", status)
	}
	wantApplied(t, db, "swaprank", 2, true)
	if begun(t, db, "swaprank", 2) {
		t.Error("the finished migration is still marked as begun")
	}
	// Copied and retired a batch per turn, never the table in one.
	if min := 2 * swapRankRows / swapBatch; turns < min {
		t.Errorf("the swap took %d turns, want at least %d", turns, min)
	}
	if builds := OnlineIndexBuilds(ctx, db); builds.Built != 0 || builds.Interrupted != 0 {
		t.Errorf("the swapped table was also indexed in place: %+v", builds)
	}
	wantSwapRankEqualsShadow(t, db)
	if got := indexSQL(t, db, "swaprank_order"); !strings.Contains(got, "swaprank") || keptIndexShape(t, got) != "on swaprank ( person , type , pop desc , key )" {
		t.Errorf("swaprank_order is %q", got)
	}
	if got := indexSQL(t, db, "swaprank_top"); got != "" {
		t.Errorf("the dropped index is still there: %s", got)
	}
	for _, name := range []string{"swaprank_swap", "swaprank_retired"} {
		if tableExists(t, db, name) {
			t.Errorf("%s is left", name)
		}
	}
	if n := onlineCount(t, db, `SELECT COUNT(*) FROM sqlite_schema WHERE type='trigger' AND name GLOB 'swaprank_swap_*'`); n != 0 {
		t.Errorf("%d triggers of the swap are left", n)
	}
	// The trigger on the other table and the view read the new table, as
	// they were written.
	if got := onlineSchemaSQL(t, db, "view", "swaprank_view"); got != viewSQL {
		t.Errorf("the view is now %q, was %q", got, viewSQL)
	}
	if got := onlineSchemaSQL(t, db, "trigger", "swaprank_credit_insert"); got != triggerSQL {
		t.Errorf("the trigger is now %q, was %q", got, triggerSQL)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO swaprank_credits(key, person) VALUES(7, 777)`); err != nil {
		t.Fatal(err)
	}
	if onlineCount(t, db, `SELECT COUNT(*) FROM swaprank WHERE key=7 AND person=777`) != 1 {
		t.Error("the trigger on the other table no longer writes the table")
	}
	if a, b := onlineCount(t, db, `SELECT COUNT(*) FROM swaprank_view`), onlineCount(t, db, `SELECT COUNT(*) FROM swaprank`); a != b {
		t.Errorf("the view reads %d rows of the table's %d", a, b)
	}
	// The new index has statistics from every row, filed under its table.
	var stat string
	if err := db.QueryRowContext(ctx, `SELECT stat FROM sqlite_stat1 WHERE tbl='swaprank' AND idx='swaprank_order'`).Scan(&stat); err != nil {
		t.Errorf("swaprank_order has no statistics: %v", err)
	} else if rows, _, _ := strings.Cut(stat, " "); rows == "" || rows == "0" {
		t.Errorf("swaprank_order has statistics %q", stat)
	}
	if n := onlineCount(t, db, `SELECT COUNT(*) FROM sqlite_stat1 WHERE tbl IN ('swaprank_swap','swaprank_retired')`); n != 0 {
		t.Errorf("%d statistics rows of the swap tables are left", n)
	}
	if err := db.QueryRowContext(ctx, `PRAGMA integrity_check`).Scan(&stat); err != nil || stat != "ok" {
		t.Errorf("integrity check: %q %v", stat, err)
	}
}

// An offline upgrade finishes a swap the server left half done by dropping
// it and applying the migration as written.
func TestOnlineIndexSwapIsFinishedOffline(t *testing.T) {
	ctx := context.Background()
	path := swapRankRegistry(t)
	db, err := openOnline(path)
	if err != nil {
		t.Fatal(err)
	}
	if !resumeOnlineSources(ctx, db, func(name string, err error) { t.Errorf("resume %s: %v", name, err) }) {
		t.Fatal("the upgrade was not resumed")
	}
	for range 3 {
		if key, err := onlineTurn(db, time.Now()); key == "" || err != nil {
			t.Fatalf("turn ran %q: %v", key, err)
		}
	}
	swapRankWrite(t, db, 1)
	if !tableExists(t, db, "swaprank_swap") {
		t.Fatal("the swap did not begin")
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	db, err = openSQLiteWithOptions(ctx, path, Options{Logger: quietOnlineLog()})
	if err != nil {
		t.Fatalf("finish the upgrade offline: %v", err)
	}
	defer db.Close()
	wantApplied(t, db, "swaprank", 2, true)
	wantSwapRankEqualsShadow(t, db)
	if got := indexSQL(t, db, "swaprank_order"); got == "" {
		t.Error("swaprank_order was not built")
	}
	for _, name := range []string{"swaprank_swap", "swaprank_retired"} {
		if tableExists(t, db, name) {
			t.Errorf("%s is left", name)
		}
	}
	if n := onlineCount(t, db, `SELECT COUNT(*) FROM sqlite_schema WHERE type='trigger' AND name GLOB 'swaprank_swap_*'`); n != 0 {
		t.Errorf("%d triggers of the swap are left", n)
	}
}

func onlineSchemaSQL(t *testing.T, db *sql.DB, kind, name string) string {
	t.Helper()
	var statement string
	if err := db.QueryRowContext(context.Background(), `SELECT sql FROM sqlite_schema WHERE type=? AND name=?`, kind, name).Scan(&statement); err != nil {
		t.Fatalf("%s %s: %v", kind, name, err)
	}
	return statement
}

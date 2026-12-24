package store

import (
	"context"
	"database/sql"
	"reflect"
	"testing"
)

// The statistics taken ahead for an index are the ones ANALYZE writes for it,
// and the planner of the connection that built the index has them.
func TestIndexStatisticsTakenAheadAreThoseOfTheIndex(t *testing.T) {
	ctx := context.Background()
	db, err := Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	must := func(q string) {
		t.Helper()
		if _, err := db.ExecContext(ctx, q); err != nil {
			t.Fatalf("%.80s: %v", q, err)
		}
	}
	must(`CREATE TABLE stats_ahead(id INTEGER PRIMARY KEY, grp INTEGER NOT NULL, name TEXT NOT NULL)`)
	must(`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<30000)
		INSERT INTO stats_ahead SELECT i, i%7, printf('name %d',i%900) FROM n`)
	indexes := []SQLiteIndex{
		{Name: "stats_ahead_grp", DDL: `CREATE INDEX stats_ahead_grp ON stats_ahead(grp, name)`},
		{Name: "stats_ahead_part", DDL: `CREATE INDEX stats_ahead_part ON stats_ahead(LOWER(name)) WHERE grp=3`},
		{Name: "stats_ahead_none", DDL: `CREATE INDEX stats_ahead_none ON stats_ahead(name) WHERE grp=99`},
	}
	ahead, err := scratchIndexStats(ctx, db, "stats_ahead", indexes)
	if err != nil {
		t.Fatal(err)
	}
	read := func(name string) (rows []string) {
		t.Helper()
		for _, q := range []string{`SELECT stat FROM sqlite_stat1 WHERE idx=?`, `SELECT neq||'|'||nlt||'|'||ndlt||'|'||hex(sample) FROM sqlite_stat4 WHERE idx=? ORDER BY 1`} {
			r, err := db.QueryContext(ctx, q, name)
			if err != nil {
				t.Fatal(err)
			}
			for r.Next() {
				var row string
				if err := r.Scan(&row); err != nil {
					t.Fatal(err)
				}
				rows = append(rows, row)
			}
			r.Close()
		}
		return rows
	}
	build := func(index SQLiteIndex, stats *statRows) {
		t.Helper()
		tx, err := db.BeginTx(ctx, &sql.TxOptions{})
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		if err := createIndexAnalyzedTx(ctx, tx, "stats_ahead", index, stats); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	for _, index := range indexes {
		build(index, nil)
		want := read(index.Name)
		must(`DROP INDEX ` + index.Name)
		if left := read(index.Name); len(left) != 0 {
			t.Fatalf("%s: dropped with %d statistics rows", index.Name, len(left))
		}
		stats := ahead[index.Name]
		if stats == nil {
			if len(want) != 0 {
				t.Errorf("%s has no statistics ahead, ANALYZE writes %d", index.Name, len(want))
			}
			continue
		}
		build(index, stats)
		if got := read(index.Name); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: statistics ahead %v\nANALYZE %v", index.Name, got, want)
		}
	}
}

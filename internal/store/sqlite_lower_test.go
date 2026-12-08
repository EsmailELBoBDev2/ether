package store

import (
	"database/sql"
	"strings"
	"testing"
)

func TestSQLiteUnicodeLowerAndFoldHelpers(t *testing.T) {
	ctx := t.Context()
	db, err := sql.Open("sqlite-cached", memoryDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	// Built-in lower() stays SQLite's C ASCII-only folder so existing LOWER()
	// expression indexes need no REINDEX and ASCII queries pay zero Go cost.
	var asciiLower, uniLower string
	if err := db.QueryRowContext(ctx, `SELECT lower('Éclair'), unicode_lower('Éclair')`).Scan(&asciiLower, &uniLower); err != nil {
		t.Fatal(err)
	}
	if asciiLower != "Éclair" {
		t.Fatalf("built-in lower('Éclair') = %q, want untouched SQLite C lower ('Éclair')", asciiLower)
	}
	if uniLower != "éclair" {
		t.Fatalf("unicode_lower('Éclair') = %q, want 'éclair'", uniLower)
	}
	var nullFold sql.NullString
	if err := db.QueryRowContext(ctx, `SELECT unicode_lower(NULL)`).Scan(&nullFold); err != nil || nullFold.Valid {
		t.Fatalf("unicode_lower(NULL) = (%v, %v), want NULL", nullFold, err)
	}

	// Verify Fold* helpers stay plain LOWER() for Postgres and ASCII SQLite,
	// and use GLOB + unicode_lower for non-ASCII SQLite.
	if got := FoldEqSQL(Postgres, "title", "éclair"); got != "LOWER(title)=?" {
		t.Fatalf("Postgres FoldEqSQL = %q", got)
	}
	if got := FoldEqSQL(SQLite, "title", "matrix"); got != "LOWER(title)=?" {
		t.Fatalf("SQLite ASCII FoldEqSQL = %q", got)
	}
	if got := FoldEqSQL(SQLite, "title", "éclair"); !strings.Contains(got, "GLOB") || !strings.Contains(got, "unicode_lower(title)=?") {
		t.Fatalf("SQLite Unicode FoldEqSQL = %q", got)
	}
	if got := FoldLikeSQL(Postgres, "title", "%éclair%"); got != `LOWER(title) LIKE ? ESCAPE '\'` {
		t.Fatalf("Postgres FoldLikeSQL = %q", got)
	}
	if got := FoldLikeSQL(SQLite, "title", "%matrix%"); got != `LOWER(title) LIKE ? ESCAPE '\'` {
		t.Fatalf("SQLite ASCII FoldLikeSQL = %q", got)
	}
	if got := FoldLikeSQL(SQLite, "title", "%éclair%"); !strings.Contains(got, "GLOB") || !strings.Contains(got, "unicode_lower(title) LIKE ?") {
		t.Fatalf("SQLite Unicode FoldLikeSQL = %q", got)
	}
	if got, args := FoldInSQL(Postgres, "genre", []string{"drama", "comédie"}); got != "LOWER(genre) IN (?,?)" || len(args) != 2 {
		t.Fatalf("Postgres FoldInSQL = (%q, %v)", got, args)
	}
	if got, args := FoldInSQL(SQLite, "genre", []string{"drama", "action"}); got != "LOWER(genre) IN (?,?)" || len(args) != 2 {
		t.Fatalf("SQLite ASCII FoldInSQL = (%q, %v)", got, args)
	}
	if got, args := FoldInSQL(SQLite, "genre", []string{"comédie"}); !strings.Contains(got, "unicode_lower(genre)=?") || len(args) != 1 || args[0] != "comédie" {
		t.Fatalf("SQLite single Unicode FoldInSQL = (%q, %v)", got, args)
	}
	if got, args := FoldInSQL(SQLite, "genre", []string{"comédie", "drama"}); !strings.Contains(got, "LOWER(genre) IN (?)") || !strings.Contains(got, "unicode_lower(genre)=?") || len(args) != 2 || args[0] != "drama" || args[1] != "comédie" {
		t.Fatalf("SQLite mixed FoldInSQL = (%q, %v)", got, args)
	}

	// Verify partial unicode_lower index is used by SQLite's planner and returns
	// the exact rows for both ASCII and non-ASCII queries.
	if _, err := db.ExecContext(ctx, `
		CREATE TABLE fold_test(name TEXT NOT NULL);
		INSERT INTO fold_test VALUES ('Matrix'), ('Éclair'), ('L''Équipe'), ('Война'), ('Éditions Lumière');
		CREATE INDEX fold_test_lower ON fold_test(LOWER(name));
		CREATE INDEX fold_test_ulower ON fold_test(unicode_lower(name)) WHERE name GLOB '`+SQLiteNonASCIIGlob+`';
	`); err != nil {
		t.Fatal(err)
	}

	pred := FoldEqSQL(SQLite, "name", "éclair")
	var plan string
	if err := db.QueryRowContext(ctx, `EXPLAIN QUERY PLAN SELECT name FROM fold_test WHERE `+pred, "éclair").Scan(new(int), new(int), new(int), &plan); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(plan, "fold_test_ulower") {
		t.Fatalf("Unicode query plan = %q, want fold_test_ulower partial index", plan)
	}
	var got string
	if err := db.QueryRowContext(ctx, `SELECT name FROM fold_test WHERE `+pred, "éclair").Scan(&got); err != nil || got != "Éclair" {
		t.Fatalf("Unicode query = (%q, %v), want Éclair", got, err)
	}

	likePred := FoldLikeSQL(SQLite, "name", "%éditions%")
	if err := db.QueryRowContext(ctx, `SELECT name FROM fold_test WHERE `+likePred, "%éditions%").Scan(&got); err != nil || got != "Éditions Lumière" {
		t.Fatalf("Unicode LIKE = (%q, %v), want Éditions Lumière", got, err)
	}

	inPred, inArgs := FoldInSQL(SQLite, "name", []string{"matrix", "война"})
	rows, err := db.QueryContext(ctx, `SELECT name FROM fold_test WHERE `+inPred+` ORDER BY name`, inArgs...)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var names []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			t.Fatal(err)
		}
		names = append(names, n)
	}
	if len(names) != 2 || names[0] != "Matrix" || names[1] != "Война" {
		t.Fatalf("mixed FoldInSQL rows = %v, want [Matrix Война]", names)
	}
}

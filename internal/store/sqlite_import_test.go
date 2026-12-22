package store

import (
	"database/sql"
	"errors"
	"slices"
	"testing"

	sqlite3 "modernc.org/sqlite/lib"
)

func TestSQLiteImportPolicy(t *testing.T) {
	for _, tc := range []struct {
		action                     int32
		object, argument, database string
		allowed                    bool
	}{
		{sqlite3.SQLITE_READ, "items", "name", "main", true},
		{sqlite3.SQLITE_INSERT, "items", "", "main", true},
		{sqlite3.SQLITE_UPDATE, "items", "name", "main", true},
		{sqlite3.SQLITE_DELETE, "items", "", "main", true},
		{sqlite3.SQLITE_FUNCTION, "", "coalesce", "", true},
		{sqlite3.SQLITE_FUNCTION, "", "writefile", "", false},
		{sqlite3.SQLITE_FUNCTION, "", "readfile", "", false},
		{sqlite3.SQLITE_FUNCTION, "", "load_extension", "", false},
		{sqlite3.SQLITE_ATTACH, "", "", "", false},
		{sqlite3.SQLITE_DETACH, "", "", "", false},
		{sqlite3.SQLITE_PRAGMA, "temp_store", "", "", false},
		{sqlite3.SQLITE_CREATE_VTABLE, "items", "", "main", false},
		{sqlite3.SQLITE_CREATE_TEMP_TABLE, "items", "", "temp", false},
		{sqlite3.SQLITE_UPDATE, "sqlite_schema", "sql", "main", false},
		{sqlite3.SQLITE_READ, "items", "name", "temp", false},
		{sqlite3.SQLITE_READ, "items", "name", "other", false},
	} {
		got := sqliteImportPolicy(tc.action, tc.object, tc.argument, tc.database)
		if tc.allowed && got != sqlite3.SQLITE_OK || !tc.allowed && got != sqlite3.SQLITE_DENY {
			t.Errorf("action %d on %q (%q, %q) returned %d", tc.action, tc.object, tc.argument, tc.database, got)
		}
	}
}

func TestSQLiteDataImportUsesNativePolicy(t *testing.T) {
	ctx := t.Context()
	const schema = `CREATE TABLE items (name TEXT);`
	const importItems = `
		BEGIN;
		INSERT INTO items VALUES ('a label with SQL punctuation');
		UPDATE items SET name = upper(name);
		COMMIT;
	`
	err := WithSQLiteDataImport(ctx, schema, []string{importItems}, func(conn *sql.Conn) error {
		var name string
		if err := conn.QueryRowContext(ctx, "SELECT name FROM items").Scan(&name); err != nil {
			return err
		}
		if name != "A LABEL WITH SQL PUNCTUATION" {
			t.Fatalf("imported name %q", name)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	// A later statement in a batch still receives authorization.
	err = WithSQLiteDataImport(ctx, schema, []string{importItems + "CREATE TABLE spare (name TEXT)"}, func(*sql.Conn) error {
		t.Fatal("read ran after import exceeded its schema permissions")
		return nil
	})
	if err == nil {
		t.Fatal("import changed the schema")
	}
}

func TestSQLiteDataImportHasAnAggregateInstructionBudget(t *testing.T) {
	ctx := t.Context()
	const schema = `CREATE TABLE items (name TEXT);`
	const finiteRead = `
		WITH RECURSIVE nums(n) AS (
			VALUES(1) UNION ALL SELECT n+1 FROM nums WHERE n < 30
		)
		SELECT sum(n) FROM nums
	`
	const steps = 20
	read := func(*sql.Conn) error { return nil }
	if err := withSQLiteDataImport(ctx, schema, []string{finiteRead}, steps, read); err != nil {
		t.Fatalf("one normal query was refused: %v", err)
	}
	if err := withSQLiteDataImport(ctx, schema, slices.Repeat([]string{finiteRead}, 20), steps, read); !errors.Is(err, errSQLiteImportBudget) {
		t.Fatalf("repeated queries exceeded the aggregate budget: %v", err)
	}
}

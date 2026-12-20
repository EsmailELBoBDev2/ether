package vault

import (
	"context"
	"database/sql"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/store"
)

func TestPostgresLibraryOrderIndexUpgrade(t *testing.T) {
	for _, mode := range []string{"offline", "online"} {
		t.Run(mode, func(t *testing.T) {
			url, ok := store.NewTestPostgresTarget(t)
			if !ok {
				t.Skip("PostgreSQL test target is unavailable")
			}
			ctx := t.Context()
			open := func(ctx context.Context, online bool) *sql.DB {
				t.Helper()
				db, _, err := store.OpenWith(ctx, store.Options{URL: url, DeferPostgresIndexes: online})
				if err != nil {
					t.Fatal(err)
				}
				return db
			}
			const component = "vault_library_indexes"
			old := open(store.WithMigrationCeiling(ctx, map[string]int{component: 1}), false)
			defer old.Close()
			legacy, missing, current := libraryOrderIndexName(SortAdded), libraryOrderIndexName(SortHealth), libraryOrderIndexName(SortSize)
			oid := func(db *sql.DB, name string) int64 {
				t.Helper()
				var id int64
				if err := db.QueryRowContext(ctx, `SELECT COALESCE(to_regclass(?)::oid::bigint, 0)`, name).Scan(&id); err != nil {
					t.Fatal(err)
				}
				return id
			}
			legacyDef := strings.Replace(libraryOrderIndexDefinition(store.Postgres, SortAdded), " NULLS FIRST", "", 1)
			if _, err := old.ExecContext(ctx, "DROP INDEX "+legacy+", "+missing+"; CREATE INDEX "+legacy+" ON "+legacyDef); err != nil {
				t.Fatal(err)
			}
			legacyOID, currentOID := oid(old, legacy), oid(old, current)
			if err := old.Close(); err != nil {
				t.Fatal(err)
			}

			db := open(ctx, mode == "online")
			defer db.Close()
			if mode == "online" {
				if oid(db, legacy) != legacyOID || oid(db, missing) != 0 {
					t.Fatal("opening the database changed the indexes before readiness")
				}
				finishCtx, cancel := context.WithTimeout(ctx, time.Minute)
				defer cancel()
				store.RunDeferredPostgresIndexes(finishCtx, db, nil, slog.Default())
				if err := finishCtx.Err(); err != nil {
					t.Fatal(err)
				}
			}
			for _, sort := range []ListSort{SortLastUsed, SortKind, SortSize, SortAdded, SortUses, SortHealth} {
				name := libraryOrderIndexName(sort)
				var options int
				if err := db.QueryRowContext(ctx, `SELECT indoption[0] FROM pg_index
 WHERE indexrelid=to_regclass(?) AND indisvalid`, name).Scan(&options); err != nil {
					t.Fatal(err)
				}
				if options != 2 { // B-tree NULLS FIRST without DESC.
					t.Fatalf("%s first-column options = %d, want 2", name, options)
				}
			}
			if oid(db, legacy) == legacyOID || oid(db, current) != currentOID {
				t.Fatal("upgrade should replace the legacy index and retain the current index")
			}
			applied, err := store.AppliedMigrations(ctx, db)
			if err != nil || applied[component] != 2 {
				t.Fatalf("%s version = %d, error = %v", component, applied[component], err)
			}
		})
	}
}

package app

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/braedonsaunders/ether/internal/store"
)

// TestIndexManifests keeps internal/store's index manifests equal to the
// indexes a freshly migrated database has, with every component of the
// server registered (this package imports them all). The SQLite run checks
// the SQLite manifest, a run with ETHER_TEST_POSTGRES the PostgreSQL one.
// After a migration adds, drops or changes an index:
//
//	ETHER_UPDATE_INDEX_MANIFEST=1 go test ./internal/app -run TestIndexManifests
//
// once without and once with ETHER_TEST_POSTGRES.
func TestIndexManifests(t *testing.T) {
	ctx := context.Background()
	db, err := store.OpenMemory(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	indexes, err := store.SchemaIndexManifest(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	if store.DialectOf(db) == store.Postgres {
		// The test server's pg_trgm lives in a schema of its own; the manifest
		// names the operator class whatever its schema (index_repair.go).
		for _, ix := range indexes {
			if bytes.Contains([]byte(ix.Def), []byte("gin_trgm_ops")) {
				t.Fatalf("index %s keeps a qualified trigram class: %s", ix.Name, ix.Def)
			}
		}
	}
	want, err := store.MarshalIndexManifest(indexes)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join("..", "store", store.IndexManifestFile(store.DialectOf(db)))
	if os.Getenv("ETHER_UPDATE_INDEX_MANIFEST") != "" {
		if err := os.WriteFile(path, want, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	have, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(have, want) {
		t.Fatalf("%s does not match the indexes of a freshly migrated %s database; regenerate it with ETHER_UPDATE_INDEX_MANIFEST=1 go test ./internal/app -run TestIndexManifests", path, store.DialectOf(db))
	}
}

// TestMissingIndexesRebuilt drops indexes the catalogue's title upsert
// triggers depend on, as an owner pruning "unused" indexes did, and checks
// that the repair finds exactly those and rebuilds them as they were.
func TestMissingIndexesRebuilt(t *testing.T) {
	ctx := context.Background()
	db, err := store.OpenMemory(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	// A fresh database lacks only what components build after start.
	baseline, err := store.MissingIndexes(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	if store.DialectOf(db) == store.Postgres {
		if len(baseline) != 1 || baseline[0].Name != "plugin_item_members_by_member" {
			t.Fatalf("fresh database reports missing indexes %v", baseline)
		}
	} else if len(baseline) != 0 {
		t.Fatalf("fresh database reports missing indexes %v", baseline)
	}
	before, err := store.SchemaIndexManifest(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	dropped := []string{"catalog_search_postings_key", "catalog_franchises_count", "catalog_titles_show"}
	for _, name := range dropped {
		if _, err := db.ExecContext(ctx, `DROP INDEX `+name); err != nil {
			t.Fatal(err)
		}
	}
	missing, err := store.MissingIndexes(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]bool{}
	for _, ix := range missing {
		found[ix.Name] = true
	}
	for _, name := range dropped {
		if !found[name] {
			t.Fatalf("dropped index %s not reported missing: %v", name, missing)
		}
	}
	if len(found) != len(dropped)+len(baseline) {
		t.Fatalf("missing indexes %v, want %v plus %v", missing, dropped, baseline)
	}
	if n, err := store.RepairMissingIndexes(ctx, db, nil); err != nil || n != len(found) {
		t.Fatalf("repair: %d, %v", n, err)
	}
	if err := store.DrainOnlineWork(ctx, db); err != nil {
		t.Fatal(err)
	}
	if missing, err := store.MissingIndexes(ctx, db); err != nil || len(missing) != 0 {
		t.Fatalf("after repair: %v, %v", missing, err)
	}
	if status := store.IndexRepair(db); status.Pending() || status.Failed != "" {
		t.Fatalf("repair status %+v", status)
	}
	after, err := store.SchemaIndexManifest(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	have := map[string]store.ExpectedIndex{}
	for _, ix := range after {
		have[ix.Name] = ix
	}
	for _, ix := range before {
		if have[ix.Name] != ix {
			t.Fatalf("index %s rebuilt as %+v, was %+v", ix.Name, have[ix.Name], ix)
		}
	}
}

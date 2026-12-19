package app

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/catalog"
	"github.com/braedonsaunders/ether/internal/config"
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
	if status := store.IndexRepair(ctx, db); status.Pending() || status.Failed != "" {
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

// TestMissingIndexesRebuiltOnAServerDatabase checks the repair on SQLite as
// a server opens its database: a file, with the client sort migration left
// to the online work queue, which builds its indexes under names of their
// own and never records the migration. The repair used to wait for that
// record forever and so never ran on a real server.
func TestMissingIndexesRebuiltOnAServerDatabase(t *testing.T) {
	if os.Getenv(store.TestPostgresEnv) != "" {
		t.Skip("SQLite only: a PostgreSQL server records every migration it applies")
	}
	ctx := context.Background()
	db := upgradedServerDatabase(t)
	defer db.Close()
	if current, err := store.IndexSchemaCurrent(ctx, db); err != nil || current {
		t.Fatalf("before the client sort indexes are built, the schema is current = %v (%v); the repair would race their build", current, err)
	}
	if err := store.ApplyDeferredIndex(ctx, db, catalog.ClientSortMigration); err != nil {
		t.Fatal(err)
	}
	if err := store.DrainOnlineWork(ctx, db); err != nil {
		t.Fatal(err)
	}
	if current, err := store.IndexSchemaCurrent(ctx, db); err != nil || !current {
		t.Fatalf("a server database with every migration applied is not current (%v): the repair never runs", err)
	}
	if missing, err := store.MissingIndexes(ctx, db); err != nil || len(missing) != 0 {
		t.Fatalf("fresh server database reports missing indexes %v, %v", missing, err)
	}
	before := indexCount(t, db, "catalog_titles")
	if _, err := db.ExecContext(ctx, `DROP INDEX catalog_search_postings_key`); err != nil {
		t.Fatal(err)
	}
	missing, err := store.MissingIndexes(ctx, db)
	if err != nil || len(missing) != 1 || missing[0].Name != "catalog_search_postings_key" {
		t.Fatalf("after dropping catalog_search_postings_key: missing %v, %v", missing, err)
	}
	if n, err := store.RepairMissingIndexes(ctx, db, quietLog()); err != nil || n != 1 {
		t.Fatalf("repair: %d, %v", n, err)
	}
	if err := store.DrainOnlineWork(ctx, db); err != nil {
		t.Fatal(err)
	}
	if !sqliteIndexExists(t, db, "catalog_search_postings_key") {
		t.Fatal("catalog_search_postings_key was not rebuilt")
	}
	// The client sort indexes live under their online names: the legacy
	// names in the manifest are the same indexes, and none is built twice.
	if after := indexCount(t, db, "catalog_titles"); after != before {
		t.Fatalf("catalog_titles had %d indexes, has %d after the repair", before, after)
	}
	if status := store.IndexRepair(ctx, db); status.Pending() || status.Failed != "" || status.Rebuilding != "" {
		t.Fatalf("repair status %+v", status)
	}
}

// TestIndexesAfterStartWork runs the index work a server does after it
// starts (the client sort indexes, the popularity rank on both of its
// copies, the title index swap, the stored lexicon's indexes) and checks
// that the repair then expects exactly the schema it finds: every index
// built after start is registered (RegisterRuntimeIndex), and every index
// dropped after start has a rule (RegisterIndexRule), or the next repair
// would build it again.
func TestIndexesAfterStartWork(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	var db *sql.DB
	if os.Getenv(store.TestPostgresEnv) != "" {
		var err error
		if db, err = store.OpenMemory(ctx); err != nil {
			t.Fatal(err)
		}
	} else {
		db = upgradedServerDatabase(t)
		if err := store.ApplyDeferredIndex(ctx, db, catalog.ClientSortMigration); err != nil {
			t.Fatal(err)
		}
	}
	defer db.Close()
	d := store.DialectOf(db)
	cat, err := catalog.New(db, nil, config.Catalog{}, quietLog())
	if err != nil {
		t.Fatal(err)
	}
	defer cat.Close()
	cat.RunPostgresStoredLexicon(ctx)

	check := func(stage string) {
		t.Helper()
		if err := store.DrainOnlineWork(ctx, db); err != nil {
			t.Fatal(err)
		}
		if current, err := store.IndexSchemaCurrent(ctx, db); err != nil || !current {
			t.Fatalf("%s: the schema is not current (%v): nothing was compared", stage, err)
		}
		missing, err := store.MissingIndexes(ctx, db)
		if err != nil {
			t.Fatal(err)
		}
		for _, ix := range missing {
			// The plugin playlist lookup is the leader's to build after
			// start (pluginitems.ensurePlaylistIndex).
			if d != store.Postgres || ix.Name != "plugin_item_members_by_member" {
				t.Fatalf("%s: %s is missing; work after start dropped it without a rule saying so (store.RegisterIndexRule)", stage, ix.Name)
			}
		}
		expected, err := store.ExpectedIndexes(d)
		if err != nil {
			t.Fatal(err)
		}
		known := map[string]bool{}
		shapes := map[string]bool{}
		for _, ix := range expected {
			if known[ix.Name] {
				t.Fatalf("index %s has two definitions", ix.Name)
			}
			known[ix.Name] = true
			shapes[fmt.Sprint(ix.Unique, ix.Table, ix.Def)] = true
		}
		live, err := store.SchemaIndexManifest(ctx, db)
		if err != nil {
			t.Fatal(err)
		}
		for _, ix := range live {
			if !known[ix.Name] && (d == store.Postgres || !shapes[fmt.Sprint(ix.Unique, ix.Table, ix.Def)]) {
				t.Fatalf("%s: %s (%s) was built after start but is not registered (store.RegisterRuntimeIndex)", stage, ix.Name, ix.Def)
			}
		}
	}
	check("fresh")
	// The first rebuild makes catalog_rank_b live, the second catalog_rank_a.
	for _, side := range []string{"b", "a"} {
		if _, err := cat.RebuildRank(ctx); err != nil {
			t.Fatal(err)
		}
		if err := cat.ReplacePopularityIndexes(ctx); err != nil {
			t.Fatal(err)
		}
		check("rank on " + side)
		name := "catalog_rank_" + side + "_pop"
		if _, err := db.ExecContext(ctx, `DROP INDEX `+name); err != nil {
			t.Fatal(err)
		}
		missing, err := store.MissingIndexes(ctx, db)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.ContainsFunc(missing, func(ix store.ExpectedIndex) bool { return ix.Name == name }) {
			t.Fatalf("the live rank copy lost %s and the check did not see it: %v", name, missing)
		}
		if _, err := store.RepairMissingIndexes(ctx, db, quietLog()); err != nil {
			t.Fatal(err)
		}
		check("rank on " + side + " repaired")
	}
}

// TestIndexDropsStayInTheirComponent keeps every new index drop in the
// component that created the index (store.RegisteredIndexDrops says why).
// The drops listed here shipped before the repair existed: every node that
// repairs indexes already knows them.
func TestIndexDropsStayInTheirComponent(t *testing.T) {
	shipped := map[string]bool{}
	for _, drop := range shippedForeignIndexDrops {
		shipped[drop] = true
	}
	for _, drop := range store.RegisteredIndexDrops() {
		if len(drop.CreatedBy) == 0 || slices.Contains(drop.CreatedBy, drop.Component) {
			continue
		}
		key := fmt.Sprintf("%s/%d %s", drop.Component, drop.Version, drop.Index)
		if !shipped[key] {
			t.Errorf("%s drops an index %v created; drop it in a new version of that component", key, drop.CreatedBy)
		}
	}
}

// shippedForeignIndexDrops are "component/version index" drops of an index
// another component created, released before 0.4.2.
var shippedForeignIndexDrops = []string{
	"catalog_person_credit_order/1 catalog_person_title_rank_top", // v0.4.2-beta.7
}

// upgradedServerDatabase is a SQLite database a server opened and finished
// upgrading, as a server does after it listens, but for the client sort
// indexes: the database predates them, so the server builds them later
// under names of their own (catalog.QueueClientSortIndexes).
func upgradedServerDatabase(t *testing.T) *sql.DB {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	old, _, err := store.OpenWith(store.WithMigrationCeiling(ctx, map[string]int{catalog.ClientSortMigration: 0}),
		store.Options{DataDir: dir, Logger: quietLog(), DeferPlannerStats: true})
	if err != nil {
		t.Fatalf("create the database: %v", err)
	}
	if err := store.CheckpointFull(ctx, old); err != nil {
		t.Fatal(err)
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	db := openAsServer(t, dir)
	if err := store.FinishUpgradeSnapshot(ctx, db); err != nil {
		t.Fatal(err)
	}
	if err := store.FinishOnlineUpgrade(ctx, db); err != nil {
		t.Fatal(err)
	}
	return db
}

func indexCount(t *testing.T, db *sql.DB, table string) int {
	t.Helper()
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_schema WHERE type='index' AND tbl_name=?`, table).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func sqliteIndexExists(t *testing.T, db *sql.DB, name string) bool {
	t.Helper()
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_schema WHERE type='index' AND name=?`, name).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n == 1
}

// TestIndexRepairChecksEachIndexAgainBeforeItsBuild drops an index the title
// index swap replaces, lets a repair pass find it missing, and only then
// records the swap, as swapTitleIndexes does right before it drops that
// index. The pass must check again before the build and leave it dropped,
// and still rebuild the other missing indexes.
//
// On PostgreSQL another builder holds the index-build session meanwhile. The
// pass stops at once and says it is queued, never that it rebuilds; the
// queued list follows the live schema (an index another node builds drops
// out of it); and releasing the session starts the pass that finishes the
// work (store.OnIndexBuildReleased), with no wait and no timer.
func TestIndexRepairChecksEachIndexAgainBeforeItsBuild(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	db, err := store.OpenMemory(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	const replaced = "catalog_titles_type_browse_year"
	for _, name := range []string{replaced, "catalog_search_postings_key"} {
		if _, err := db.ExecContext(ctx, `DROP INDEX `+name); err != nil {
			t.Fatal(err)
		}
	}
	swap := func() {
		if _, err := db.ExecContext(ctx, `INSERT INTO catalog_meta(k,v) VALUES('title_indexes_swapped','1') ON CONFLICT(k) DO UPDATE SET v=excluded.v`); err != nil {
			t.Fatal(err)
		}
	}
	if store.DialectOf(db) == store.Postgres {
		passes := make(chan error, 4)
		store.OnIndexBuildReleased(db, func() {
			_, err := store.RepairMissingIndexes(ctx, db, quietLog())
			passes <- err
		})
		defer store.OnIndexBuildReleased(db, nil)
		held, release := make(chan struct{}), make(chan struct{})
		released := false
		defer func() {
			if !released {
				close(release)
			}
		}()
		holder := make(chan error, 1)
		go func() {
			_, err := store.TryPostgresIndexBuild(ctx, db, func(*sql.Conn) error {
				close(held)
				<-release
				return nil
			})
			holder <- err
		}()
		<-held
		// The session is taken: the pass returns at once, queued. A fresh
		// schema also lacks the playlist lookup its leader builds after
		// start.
		if n, err := store.RepairMissingIndexes(ctx, db, quietLog()); err != nil || n != 3 {
			t.Fatalf("repair: %d, %v", n, err)
		}
		if status := store.IndexRepair(ctx, db); !status.Queued || status.Rebuilding != "" || len(status.Missing) != 3 {
			t.Fatalf("queued: status %+v", status)
		}
		// Another node builds one of them: the queued list follows.
		if _, err := db.ExecContext(ctx, `CREATE INDEX catalog_search_postings_key ON catalog_search_postings(key,gram,tier)`); err != nil {
			t.Fatal(err)
		}
		if status := store.IndexRepair(ctx, db); !status.Queued || len(status.Missing) != 2 || slices.Contains(status.Missing, "catalog_search_postings_key") {
			t.Fatalf("after another node built catalog_search_postings_key: status %+v", status)
		}
		swap()
		close(release)
		released = true
		if err := <-holder; err != nil {
			t.Fatal(err)
		}
		// The holder's release starts the pass that finishes the work.
		select {
		case err := <-passes:
			if err != nil {
				t.Fatal(err)
			}
		case <-ctx.Done():
			t.Fatal("releasing the index-build session started no repair pass")
		}
		if valid, err := store.PostgresIndexValid(ctx, db, "plugin_item_members_by_member"); err != nil || !valid {
			t.Fatalf("the pass the release started did not build plugin_item_members_by_member (%v)", err)
		}
	} else {
		if n, err := store.RepairMissingIndexes(ctx, db, quietLog()); err != nil || n != 2 {
			t.Fatalf("repair: %d, %v", n, err)
		}
		swap()
		if err := store.DrainOnlineWork(ctx, db); err != nil {
			t.Fatal(err)
		}
	}
	live, err := store.SchemaIndexManifest(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, ix := range live {
		names[ix.Name] = true
	}
	if names[replaced] {
		t.Fatalf("the repair rebuilt %s after the swap was recorded", replaced)
	}
	if !names["catalog_search_postings_key"] {
		t.Fatal("the repair did not rebuild catalog_search_postings_key")
	}
	if status := store.IndexRepair(ctx, db); status.Pending() || status.Failed != "" || status.Rebuilding != "" || status.Queued {
		t.Fatalf("repair status %+v", status)
	}
}

// TestMissingIndexesSeesACopyUnderAnotherName checks that an index that
// exists under another name, spelled differently, is not built twice, and
// that one that differs is. PostgreSQL compares the indexes' structure, not
// pg_get_indexdef's text, which changes between versions and never matches
// the definitions components register in their own words.
func TestMissingIndexesSeesACopyUnderAnotherName(t *testing.T) {
	ctx := context.Background()
	db, err := store.OpenMemory(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	pg := store.DialectOf(db) == store.Postgres
	reported := func(name string) bool {
		t.Helper()
		missing, err := store.MissingIndexes(ctx, db)
		if err != nil {
			t.Fatal(err)
		}
		return slices.ContainsFunc(missing, func(ix store.ExpectedIndex) bool { return ix.Name == name })
	}
	exec := func(statement string) {
		t.Helper()
		if _, err := db.ExecContext(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	exec(`DROP INDEX catalog_search_postings_key`)
	if pg {
		exec(`CREATE INDEX postings_copy ON catalog_search_postings USING btree ("key", gram ASC, tier)`)
	} else {
		exec(`CREATE INDEX postings_copy ON catalog_search_postings ( key , gram, tier )`)
	}
	if reported("catalog_search_postings_key") {
		t.Fatal("catalog_search_postings_key is reported missing beside a copy of it")
	}
	exec(`DROP INDEX postings_copy`)
	exec(`CREATE INDEX postings_other ON catalog_search_postings (gram, key, tier)`)
	if !reported("catalog_search_postings_key") {
		t.Fatal("an index of other columns counts as catalog_search_postings_key")
	}
	if pg {
		// Registered in the component's words, not PostgreSQL's.
		if !reported("plugin_item_members_by_member") {
			t.Fatal("a fresh schema is expected to lack plugin_item_members_by_member")
		}
		exec(`CREATE INDEX members_copy ON plugin_item_members USING btree (item_ref, member_ref, "position")`)
		if reported("plugin_item_members_by_member") {
			t.Fatal("plugin_item_members_by_member is reported missing beside a copy of it")
		}
	}
}

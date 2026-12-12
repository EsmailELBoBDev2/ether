package store

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const forkBuild = "0.3.35+fork.133"

// withBuild makes the running binary report version.
func withBuild(t *testing.T, version string) {
	t.Helper()
	prev := buildVersion
	buildVersion = func() string { return version }
	t.Cleanup(func() { buildVersion = prev })
}

// withMigrations registers extra migrations until the test ends.
func withMigrations(t *testing.T, extra ...migration) {
	t.Helper()
	regMu.Lock()
	saved := migrations
	migrations = append(append([]migration(nil), saved...), extra...)
	regMu.Unlock()
	t.Cleanup(func() {
		regMu.Lock()
		migrations = saved
		regMu.Unlock()
	})
}

func registeredMigration(t *testing.T, component string, version int) migration {
	t.Helper()
	for _, m := range registered() {
		if m.component == component && m.version == version {
			return m
		}
	}
	t.Fatalf("%s/%d is not registered", component, version)
	return migration{}
}

func TestReleaseBuild(t *testing.T) {
	for v, want := range map[string]bool{
		"0.4.0": true, "v0.4.0": true, "0.4.0-beta.1": true,
		forkBuild: false, "dev": false, "": false, "pr-1342": false, "0.4.1-SNAPSHOT-abc1234": false,
	} {
		if got := releaseBuild(v); got != want {
			t.Errorf("releaseBuild(%q) = %v, want %v", v, got, want)
		}
	}
}

// Every applied migration records this binary's fingerprint of it and its
// build, whether it came with a new database or was applied to an old one.
func TestMigrationsRecordFingerprintAndBuild(t *testing.T) {
	ctx := context.Background()
	withBuild(t, "0.4.0")
	path := filepath.Join(t.TempDir(), "ether.db")
	db, err := OpenPath(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	db.Close()
	probe := migration{component: "provprobe", version: 1, sql: `CREATE TABLE provprobe(id INTEGER)`}
	withMigrations(t, probe)
	if db, err = OpenPath(ctx, path); err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, m := range []migration{registeredMigration(t, "storetest", 1), registeredMigration(t, "provprobe", 1)} {
		var fp, build string
		if err := db.QueryRowContext(ctx, `SELECT fingerprint, build FROM schema_migrations WHERE component=? AND version=?`,
			m.component, m.version).Scan(&fp, &build); err != nil {
			t.Fatal(err)
		}
		if fp != m.fingerprint(SQLite) || build != "0.4.0" {
			t.Fatalf("%s/%d recorded fingerprint %q build %q", m.component, m.version, fp, build)
		}
	}
	// An official release keeps no copy from before itself.
	if snap := newestBeforeBuild(path); snap != "" {
		t.Fatalf("release build kept %s", snap)
	}
}

// A schema_migrations table from before builds were recorded gains the
// columns; its rows stay empty and are trusted.
func TestLegacyMigrationRowsAreNotBackfilled(t *testing.T) {
	ctx := context.Background()
	withBuild(t, "0.4.0")
	path := filepath.Join(t.TempDir(), "ether.db")
	db, err := OpenPath(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	// Rebuild the table as an older release left it.
	if _, err := db.ExecContext(ctx, `CREATE TABLE old_migrations AS SELECT component, version FROM schema_migrations;
DROP TABLE schema_migrations;
CREATE TABLE schema_migrations (component TEXT NOT NULL, version INTEGER NOT NULL, PRIMARY KEY (component, version));
INSERT INTO schema_migrations SELECT component, version FROM old_migrations;
DROP TABLE old_migrations;`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	if db, err = OpenPath(ctx, path); err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var n int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM schema_migrations WHERE fingerprint<>'' OR build<>''`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("legacy rows backfilled: %d (%v)", n, err)
	}
}

func TestForeignAppliedRows(t *testing.T) {
	ctx := context.Background()
	withBuild(t, "0.4.0")
	db, err := OpenPath(ctx, filepath.Join(t.TempDir(), "ether.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	own := registeredMigration(t, "storetest", 1).fingerprint(SQLite)
	for _, tc := range []struct {
		name    string
		setup   string
		args    []any
		foreign []string
	}{
		{"release rows", ``, nil, nil},
		// Like stats/24: a release corrected the SQL a fork applied, and
		// every table it creates is there.
		{"fork applied different SQL with the schema in place",
			`UPDATE schema_migrations SET fingerprint='fork', build=? WHERE component='storetest' AND version=1`,
			[]any{forkBuild}, nil},
		{"fork applied different SQL without this binary's tables",
			`UPDATE schema_migrations SET fingerprint='fork', build=? WHERE component='storetest' AND version=1;
ALTER TABLE storetest_settings RENAME TO storetest_fork_settings`,
			[]any{forkBuild}, []string{"storetest/1 by " + forkBuild}},
		{"fork applied versions beyond this binary",
			`INSERT INTO schema_migrations(component, version, fingerprint, build) VALUES ('storetest', 7, 'f7', ?), ('storetest', 8, 'f8', ?)`,
			[]any{forkBuild, forkBuild}, []string{"storetest/7 by " + forkBuild, "storetest/8 by " + forkBuild}},
		{"fork applied the same SQL",
			`UPDATE schema_migrations SET fingerprint=?, build=? WHERE component='storetest' AND version=1`,
			[]any{own, forkBuild}, nil},
		{"release applied different SQL",
			`UPDATE schema_migrations SET fingerprint='older release', build='0.3.35' WHERE component='storetest' AND version=1`,
			nil, nil},
		{"release applied versions beyond this binary",
			`INSERT INTO schema_migrations(component, version, fingerprint, build) VALUES ('storetest', 7, 'f7', '0.5.0')`,
			nil, nil},
		{"legacy rows without a build",
			`UPDATE schema_migrations SET fingerprint='', build='' WHERE component='storetest' AND version=1;
INSERT INTO schema_migrations(component, version) VALUES ('storetest', 9)`,
			nil, nil},
		{"fork-only component",
			`INSERT INTO schema_migrations(component, version, fingerprint, build) VALUES ('forkonly', 1, 'x', ?)`,
			[]any{forkBuild}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := db.ExecContext(ctx, `DELETE FROM schema_migrations WHERE (component='storetest' AND version>2) OR component='forkonly';
UPDATE schema_migrations SET fingerprint=?, build='0.4.0' WHERE component='storetest' AND version=1`, own); err != nil {
				t.Fatal(err)
			}
			var renamed int
			if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE name='storetest_fork_settings'`).Scan(&renamed); err != nil {
				t.Fatal(err)
			}
			if renamed > 0 {
				if _, err := db.ExecContext(ctx, `ALTER TABLE storetest_fork_settings RENAME TO storetest_settings`); err != nil {
					t.Fatal(err)
				}
			}
			if tc.setup != "" {
				if _, err := db.ExecContext(ctx, tc.setup, tc.args...); err != nil {
					t.Fatal(err)
				}
			}
			found, err := foreignApplied(ctx, db, SQLite, registered())
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, a := range found {
				got = append(got, a.String())
			}
			if strings.Join(got, ",") != strings.Join(tc.foreign, ",") {
				t.Fatalf("foreign %v, want %v", got, tc.foreign)
			}
		})
	}
}

// A database a fork changed is refused before anything is copied or
// migrated, and the refusal names the copy from before that build.
func TestForeignSchemaStopsBeforeMigrating(t *testing.T) {
	ctx := context.Background()
	withBuild(t, "0.4.0")
	path := filepath.Join(t.TempDir(), "ether.db")
	db, err := OpenPath(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	// The fork's storetest/1 made other tables than this binary's.
	if _, err := db.ExecContext(ctx, `UPDATE schema_migrations SET fingerprint='fork', build=? WHERE component='storetest' AND version=1;
DROP TABLE storetest_child`, forkBuild); err != nil {
		t.Fatal(err)
	}
	db.Close()
	before := beforeBuildPath(path, forkBuild)
	if err := os.WriteFile(before, []byte("copy"), 0o600); err != nil {
		t.Fatal(err)
	}
	withMigrations(t, migration{component: "provprobe", version: 1, sql: `CREATE TABLE provprobe(id INTEGER)`})

	_, err = OpenPath(ctx, path)
	var foreign *ForeignSchemaError
	if !errors.As(err, &foreign) || !IsForeignSchema(err) {
		t.Fatalf("open: %v", err)
	}
	if foreign.Snapshot != before || !strings.Contains(err.Error(), "storetest/1 by "+forkBuild) {
		t.Fatalf("error %v (snapshot %q)", err, foreign.Snapshot)
	}
	raw, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	var n int
	if err := raw.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE name='provprobe'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("pending migration ran: %d (%v)", n, err)
	}
	if err := raw.QueryRowContext(ctx, `SELECT COUNT(*) FROM schema_migrations WHERE component='provprobe'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("pending migration recorded: %d (%v)", n, err)
	}
	if _, err := os.Stat(path + PreMigrateSuffix); !os.IsNotExist(err) {
		t.Fatalf("pre-migrate snapshot taken: %v", err)
	}
	// Migrate refuses too, inside the migration run.
	if err := migrateSQLite(ctx, raw, nil); !IsForeignSchema(err) {
		t.Fatalf("migrate: %v", err)
	}
	raw.Close()

	// A build that is not a release never stops over it.
	withBuild(t, "dev")
	db, err = OpenPath(ctx, path)
	if err != nil {
		t.Fatalf("dev build refused: %v", err)
	}
	db.Close()
}

// An official release checks a fork-applied migration it defines
// differently against the schema: a missing table or column is foreign, a
// missing index is not. Builds that are not releases never check.
func TestForeignSchemaChecksTablesAndColumns(t *testing.T) {
	withMigrations(t,
		migration{component: "provschema", version: 1, sql: `-- CREATE TABLE provschema_comment(id INTEGER)
CREATE TABLE IF NOT EXISTS provschema_problems(id INTEGER PRIMARY KEY, note TEXT NOT NULL DEFAULT 'CREATE TABLE provschema_literal(x)')`},
		migration{component: "provschema", version: 2, sql: `ALTER TABLE provschema_problems ADD COLUMN release_id TEXT NOT NULL DEFAULT ''`},
		migration{component: "provschema", version: 3, sql: `CREATE UNIQUE INDEX IF NOT EXISTS provschema_release ON provschema_problems(release_id)`},
	)
	for _, tc := range []struct {
		name    string
		fork    int    // the version the fork applied with other SQL
		setup   string // what the fork's version did instead
		foreign bool
	}{
		// problems/1: the fork's version created other tables.
		{"table missing", 1, `DROP TABLE provschema_problems; CREATE TABLE provschema_situations(id INTEGER)`, true},
		// Names in comments and literals are not expected.
		{"table present", 1, ``, false},
		// stats/24: the fork and the release add the same column.
		{"column present", 2, ``, false},
		{"column missing", 2, `DROP INDEX provschema_release; ALTER TABLE provschema_problems DROP COLUMN release_id`, true},
		{"index missing", 3, `DROP INDEX provschema_release`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			withBuild(t, "0.4.0")
			db, err := OpenPath(ctx, filepath.Join(t.TempDir(), "ether.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			if _, err := db.ExecContext(ctx, `UPDATE schema_migrations SET fingerprint='fork', build=? WHERE component='provschema' AND version=?`, forkBuild, tc.fork); err != nil {
				t.Fatal(err)
			}
			if tc.setup != "" {
				if _, err := db.ExecContext(ctx, tc.setup); err != nil {
					t.Fatal(err)
				}
			}
			err = checkForeignSchema(ctx, db, SQLite, "")
			if IsForeignSchema(err) != tc.foreign || (err != nil && !IsForeignSchema(err)) {
				t.Fatalf("release check: %v, want foreign %v", err, tc.foreign)
			}
			withBuild(t, "dev")
			if err := checkForeignSchema(ctx, db, SQLite, ""); err != nil {
				t.Fatalf("dev build checked: %v", err)
			}
			withBuild(t, forkBuild)
			if err := checkForeignSchema(ctx, db, SQLite, ""); err != nil {
				t.Fatalf("fork build checked: %v", err)
			}
		})
	}
}

// The first start of a build that is not an official release on a
// database only releases migrated keeps a copy from before it, once, and
// the copy is never retired.
func TestSnapshotBeforeNonReleaseBuild(t *testing.T) {
	ctx := context.Background()
	withBuild(t, "0.4.0")
	path := filepath.Join(t.TempDir(), "ether.db")
	db, err := OpenPath(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `CREATE TABLE premig_t (v TEXT); INSERT INTO premig_t VALUES ('release')`); err != nil {
		t.Fatal(err)
	}
	db.Close()

	withBuild(t, forkBuild)
	// Nothing to migrate: the fork changes no schema and keeps no copy.
	if db, err = OpenPath(ctx, path); err != nil {
		t.Fatal(err)
	}
	db.Close()
	snap := beforeBuildPath(path, forkBuild)
	if _, err := os.Stat(snap); !os.IsNotExist(err) {
		t.Fatalf("copy kept without migrations: %v", err)
	}

	withMigrations(t, migration{component: "provprobe", version: 1, sql: `CREATE TABLE provprobe(id INTEGER)`})
	if db, err = openSQLite(ctx, path, []SnapshotFile{{Name: "config.json", Data: []byte(`{}`)}}, nil); err != nil {
		t.Fatal(err)
	}
	if filepath.Base(snap) != "ether.db.before-"+forkBuild+".bak" {
		t.Fatalf("copy named %s", filepath.Base(snap))
	}
	if v := snapshotValue(t, snap); v != "release" {
		t.Fatalf("copy holds %q", v)
	}
	if _, err := os.Stat(filepath.Join(snap+PreMigrateFilesSuffix, "config.json")); err != nil {
		t.Fatalf("settings not kept with the copy: %v", err)
	}
	var build string
	if err := db.QueryRowContext(ctx, `SELECT build FROM schema_migrations WHERE component='provprobe'`).Scan(&build); err != nil || build != forkBuild {
		t.Fatalf("provprobe applied by %q (%v)", build, err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE premig_t SET v='fork'`); err != nil {
		t.Fatal(err)
	}
	db.Close()

	// The fork has migrated the database now: a later start, even of
	// another non-release build, does not replace the copy.
	withBuild(t, "0.3.35+fork.134")
	withMigrations(t, migration{component: "provprobe", version: 2, sql: `CREATE TABLE provprobe2(id INTEGER)`})
	if db, err = OpenPath(ctx, path); err != nil {
		t.Fatal(err)
	}
	if v := snapshotValue(t, snap); v != "release" {
		t.Fatalf("copy replaced: %q", v)
	}
	if other := beforeBuildPath(path, "0.3.35+fork.134"); fileExists(other) {
		t.Fatalf("second copy %s", other)
	}
	// Upkeep that retires the pre-migrate snapshot leaves it alone.
	old := time.Now().Add(-2 * PreMigrateMaxAge)
	if err := os.Chtimes(snap, old, old); err != nil {
		t.Fatal(err)
	}
	finishPreMigrate(path)
	sweepPreMigrate(ctx, db, path, time.Now().Add(2*PreMigrateMaxAge))
	db.Close()
	if !fileExists(snap) {
		t.Fatal("copy from before the build was retired")
	}
	if got := newestBeforeBuild(path); got != snap {
		t.Fatalf("newest copy %q, want %q", got, snap)
	}
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

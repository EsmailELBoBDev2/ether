package store

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"modernc.org/libc"
	sqlite3 "modernc.org/sqlite/lib"
)

func TestCompactSpaceBudgetForLargeDatabase(t *testing.T) {
	const size = 26 << 30
	const oneCopy = size + 256<<20
	for _, tc := range []struct {
		name                string
		shared, incremental bool
		diskFree, tempFree  int64
		wantDisk, wantTemp  int64
		wantBlocked         string
	}{
		{
			name: "shared volume cannot fund both copies", shared: true,
			diskFree: 40 << 30, tempFree: 40 << 30, wantDisk: 2 * oneCopy, wantBlocked: "disk",
		},
		{
			name: "shared volume can fund both copies", shared: true,
			diskFree: 2 * oneCopy, tempFree: 2 * oneCopy, wantDisk: 2 * oneCopy,
		},
		{
			name: "lower shared volume measurement is one byte short", shared: true,
			diskFree: 2 * oneCopy, tempFree: 2*oneCopy - 1, wantDisk: 2 * oneCopy, wantBlocked: "disk",
		},
		{
			name:     "separate volumes fund one copy each",
			diskFree: oneCopy, tempFree: oneCopy, wantDisk: oneCopy, wantTemp: oneCopy,
		},
		{
			name:     "separate temp volume is short",
			diskFree: 2 * oneCopy, tempFree: oneCopy - 1, wantDisk: oneCopy, wantTemp: oneCopy, wantBlocked: "temp",
		},
		{
			name:     "database volume is short",
			diskFree: oneCopy - 1, tempFree: 2 * oneCopy, wantDisk: oneCopy, wantTemp: oneCopy, wantBlocked: "disk",
		},
		{
			name: "once converted compaction stays unnecessary", shared: true, incremental: true,
			diskFree: 2 * oneCopy, tempFree: 2 * oneCopy, wantDisk: 2 * oneCopy, wantBlocked: "incremental",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			plan := CompactPlan{
				DatabaseBytes: size, ReclaimableBytes: 1 << 30, Incremental: tc.incremental,
				DiskFreeBytes: tc.diskFree, TempFreeBytes: tc.tempFree,
			}
			plan.checkSpace(tc.shared)
			if plan.NeedBytes != tc.wantDisk || plan.TempNeedBytes != tc.wantTemp ||
				plan.Blocked != tc.wantBlocked || plan.Ready != (tc.wantBlocked == "") {
				t.Fatalf("plan %+v, want disk=%d temp=%d blocked=%q", plan, tc.wantDisk, tc.wantTemp, tc.wantBlocked)
			}
		})
	}
}

func TestPlanCompactMeasuresSelectedSQLiteVolume(t *testing.T) {
	dbDir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", sqliteFileURI(filepath.Join(dbDir, "ether.db")))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE keep(id INTEGER PRIMARY KEY)`); err != nil {
		t.Fatal(err)
	}
	tempDir, err := compactTempDir("")
	if err != nil {
		t.Fatal(err)
	}
	probeErr := errors.New("volume probe failed")
	for _, tc := range []struct {
		name, failed      string
		shared, wantReady bool
	}{
		{name: "distinct volumes", wantReady: true},
		{name: "shared volume", shared: true},
		{name: "database measurement error", failed: "database volume"},
		{name: "temp measurement error", failed: "temporary volume"},
		{name: "identity error with successful measurements", failed: "compare SQLite"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var measured []string
			usage := func(dir string) (int64, int64, error) {
				measured = append(measured, dir)
				if len(measured) == 1 && tc.failed == "database volume" || len(measured) == 2 && tc.failed == "temporary volume" {
					return 0, 0, probeErr
				}
				return 1 << 30, 400 << 20, nil
			}
			var compared bool
			identity := func(disk, temp string) (bool, error) {
				compared = true
				if disk != dbDir || temp != tempDir {
					t.Fatalf("compared %q and %q, want %q and %q", disk, temp, dbDir, tempDir)
				}
				if tc.failed == "compare SQLite" {
					return false, probeErr
				}
				return tc.shared, nil
			}
			plan, err := planCompact(t.Context(), db, usage, identity)
			if tc.failed == "" {
				if err != nil || plan.Ready != tc.wantReady || tc.shared && plan.Blocked != "disk" {
					t.Fatalf("plan %+v, err %v, want ready=%v", plan, err, tc.wantReady)
				}
			} else if !errors.Is(err, probeErr) || !strings.Contains(err.Error(), tc.failed) || plan.Ready {
				t.Fatalf("plan %+v, err %v, want %s error and no admission", plan, err, tc.failed)
			}
			wantMeasured := []string{dbDir, tempDir}
			if tc.failed == "database volume" {
				wantMeasured = wantMeasured[:1]
			}
			if !slices.Equal(measured, wantMeasured) || compared != (tc.failed == "" || tc.failed == "compare SQLite") {
				t.Fatalf("measured %v, want %v, compared=%v", measured, wantMeasured, compared)
			}
		})
	}
}

// Open a disposable database via the same public C API the driver uses.
// Its file control supplies the VFS answer without accessing driver internals.
func sqliteVFSTempFilename(t *testing.T, dbPath string) func() string {
	t.Helper()
	tls := libc.NewTLS()
	t.Cleanup(tls.Close)
	path, err := libc.CString(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer libc.Xfree(tls, path)
	out := libc.Xcalloc(tls, 1, 8)
	if out == 0 {
		t.Fatal("allocate SQLite output pointer")
	}
	t.Cleanup(func() { libc.Xfree(tls, out) })
	rc := sqlite3.Xsqlite3_open_v2(tls, path, out, sqlite3.SQLITE_OPEN_READWRITE|sqlite3.SQLITE_OPEN_CREATE, 0)
	handle := libc.AtomicLoadPUintptr(out)
	if handle != 0 {
		t.Cleanup(func() { sqlite3.Xsqlite3_close_v2(tls, handle) })
	}
	if rc != sqlite3.SQLITE_OK {
		t.Fatalf("SQLite open %q returned %d", dbPath, rc)
	}
	return func() string {
		t.Helper()
		libc.AtomicStorePUintptr(out, 0)
		rc := sqlite3.Xsqlite3_file_control(tls, handle, 0, sqlite3.SQLITE_FCNTL_TEMPFILENAME, out)
		name := libc.AtomicLoadPUintptr(out)
		if name != 0 {
			defer sqlite3.Xsqlite3_free(tls, name)
		}
		if rc != sqlite3.SQLITE_OK || name == 0 {
			t.Fatalf("SQLite temp filename returned %d", rc)
		}
		return libc.GoString(name)
	}
}

// A database created before incremental vacuum converts once, when asked, and then
// hands freed pages back to the filesystem, keeping its rows.
func TestConvertAutoVacuumThenReleaseFreePages(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "ether.db")
	old, err := sql.Open("sqlite", "file:"+path+"?_pragma=journal_mode(WAL)")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := old.ExecContext(ctx, `CREATE TABLE space_test_t(id INTEGER PRIMARY KEY, v BLOB); WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<4000) INSERT INTO space_test_t SELECT i, randomblob(4000) FROM n`); err != nil {
		t.Fatal(err)
	}
	old.Close()

	db, err := OpenPath(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	pragma := func(name string) int64 {
		var v int64
		if err := db.QueryRowContext(ctx, `PRAGMA `+name).Scan(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	if pragma("auto_vacuum") != 0 {
		t.Fatal("an existing database must not convert on an ordinary open")
	}
	if _, err := db.ExecContext(ctx, `DELETE FROM space_test_t WHERE id>3500`); err != nil {
		t.Fatal(err)
	}
	legacyPages := pragma("page_count")
	if freed, err := ReleaseFreePages(ctx, db); err != nil || freed != 0 || pragma("page_count") != legacyPages {
		t.Fatalf("legacy release returned %d pages, err %v", freed, err)
	}
	plan, err := Compact(ctx, db)
	if err != nil || !plan.Incremental || plan.Ready {
		t.Fatalf("compact: %+v %v", plan, err)
	}
	if _, err := Compact(ctx, db); !errors.Is(err, ErrCompactBlocked) {
		t.Fatalf("second compact: %v", err)
	}
	if pragma("auto_vacuum") != autoVacuumIncremental {
		t.Fatalf("auto_vacuum = %d after conversion", pragma("auto_vacuum"))
	}
	if after := pragma("page_count"); after >= legacyPages {
		t.Fatalf("legacy conversion did not shrink the database: %d to %d pages", legacyPages, after)
	}
	if _, err := db.ExecContext(ctx, `DELETE FROM space_test_t WHERE id>1000`); err != nil {
		t.Fatal(err)
	}
	before := pragma("page_count")
	n, err := ReleaseFreePages(ctx, db)
	if err != nil || n == 0 {
		t.Fatalf("released %d pages, err %v", n, err)
	}
	if free := pragma("freelist_count"); free > vacuumSlackPages {
		t.Fatalf("freelist %d after release", free)
	}
	if after := pragma("page_count"); after > before-n { // pointer-map pages go too
		t.Fatalf("page_count %d -> %d, released %d", before, after, n)
	}
	var rows int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM space_test_t`).Scan(&rows); err != nil || rows != 1000 {
		t.Fatalf("rows %d err %v", rows, err)
	}
}

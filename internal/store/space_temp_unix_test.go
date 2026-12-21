//go:build !windows

package store

import (
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestCompactTempDirFollowsSQLiteSearchOrder(t *testing.T) {
	root := t.TempDir()
	configured, sqlite, system := t.TempDir(), t.TempDir(), t.TempDir()
	t.Setenv("SQLITE_TMPDIR", sqlite)
	t.Setenv("TMPDIR", system)

	check := func(override, want string) {
		t.Helper()
		got, err := compactTempDir(override)
		if err != nil || got != want {
			t.Fatalf("compactTempDir(%q) = %q, %v, want %q", override, got, err, want)
		}
	}
	check(configured, configured)
	check(filepath.Join(root, "missing"), sqlite)
	t.Setenv("SQLITE_TMPDIR", filepath.Join(root, "missing"))
	check("", system)
}

func TestPlanCompactMeasuresSelectedSQLiteVolume(t *testing.T) {
	dbDir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	goTemp, sqliteTemp := t.TempDir(), t.TempDir()
	notDirectory := filepath.Join(dbDir, "not-a-directory")
	if err := os.WriteFile(notDirectory, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", sqliteFileURI(filepath.Join(dbDir, "ether.db")))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := db.Exec(`CREATE TABLE keep(id INTEGER PRIMARY KEY)`); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", goTemp)

	measureErr := errors.New("capacity unavailable")
	for _, tc := range []struct {
		name, sqliteSetting, selected string
		separate, wantReady           bool
		measureErr                    error
	}{
		{name: "SQLite override uses a separate volume", sqliteSetting: sqliteTemp, selected: sqliteTemp, separate: true, wantReady: true},
		{name: "SQLite override shares the database volume", sqliteSetting: sqliteTemp, selected: sqliteTemp},
		{name: "unset SQLite override falls back to TMPDIR", selected: goTemp, separate: true},
		{name: "unusable SQLite override falls back to TMPDIR", sqliteSetting: notDirectory, selected: goTemp, separate: true},
		{name: "selected volume cannot be measured", sqliteSetting: sqliteTemp, selected: sqliteTemp, separate: true, measureErr: measureErr},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("SQLITE_TMPDIR", tc.sqliteSetting)
			var measured []string
			usage := func(dir string) (int64, int64, error) {
				measured = append(measured, dir)
				switch dir {
				case dbDir:
					return 1 << 30, 400 << 20, nil
				case sqliteTemp:
					return 1 << 30, 400 << 20, tc.measureErr
				case goTemp:
					return 1 << 30, 128 << 20, nil
				default:
					t.Fatalf("unexpected volume measurement: %s", dir)
					return 0, 0, nil
				}
			}
			sameVolume := func(disk, temp string) bool {
				if disk != dbDir || temp != tc.selected {
					t.Fatalf("compared volumes %q and %q, want %q and %q", disk, temp, dbDir, tc.selected)
				}
				return !tc.separate
			}
			plan, err := planCompact(t.Context(), db, usage, sameVolume)
			if !errors.Is(err, tc.measureErr) || plan.Ready != tc.wantReady {
				t.Fatalf("plan %+v, err %v, want ready=%v err=%v", plan, err, tc.wantReady, tc.measureErr)
			}
			if tc.measureErr == nil && !tc.wantReady {
				wantBlocked := "temp"
				if !tc.separate {
					wantBlocked = "disk"
				}
				if plan.Blocked != wantBlocked {
					t.Errorf("blocked=%q, want %q", plan.Blocked, wantBlocked)
				}
			}
			if !slices.Equal(measured, []string{dbDir, tc.selected}) {
				t.Fatalf("measured %v, want database plus %q", measured, tc.selected)
			}
		})
	}
}

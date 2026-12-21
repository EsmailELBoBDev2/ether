package app

import (
	"bytes"
	"database/sql"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/braedonsaunders/ether/internal/livestat"
)

func TestLegacyUpgradeLeavesSpaceReusableUntilConversion(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "ether.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.ExecContext(ctx, `CREATE TABLE abandoned(payload BLOB);
		INSERT INTO abandoned VALUES(zeroblob(32768)); DROP TABLE abandoned;`); err != nil {
		t.Fatal(err)
	}
	marker := path + upgradeSpaceSuffix
	if err := os.WriteFile(marker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	before, err := livestat.Size(path)
	if err != nil {
		t.Fatal(err)
	}
	var log bytes.Buffer
	a := &App{db: db, log: slog.New(slog.NewTextHandler(&log, nil))}
	a.prepareUpgradeSpace(ctx, path)
	if !a.upgradeSpacePending.Load() {
		t.Fatal("the retained marker did not schedule space cleanup")
	}
	if err := a.releaseUpgradeSpace(ctx, path); err != nil {
		t.Fatal(err)
	}
	if a.upgradeSpacePending.Load() {
		t.Fatal("legacy pages waiting for routine conversion blocked the integrity check")
	}
	if after, err := livestat.Size(path); err != nil || after != before {
		t.Fatalf("legacy file changed size from %d to %d (%v)", before, after, err)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("legacy marker disappeared: %v", err)
	}
	if strings.Contains(log.String(), "returned free space") {
		t.Fatalf("legacy cleanup falsely reported freeing space: %s", log.String())
	}
}

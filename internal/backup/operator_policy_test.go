package backup

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/operatorpolicy"
	"github.com/braedonsaunders/ether/internal/store"
)

func TestOperatorPolicySurvivesBackupRestore(t *testing.T) {
	ctx := context.Background()
	t.Setenv(operatorpolicy.DisableEnv, "downloads")
	cfg, err := config.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Dir(cfg.Path())
	if err := cfg.Update(func(c *config.Config) error { c.Server.FriendlyName = "Household"; return nil }); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s := New(db, cfg.Path(), filepath.Join(dir, "backups"), 1)
	snap, err := s.Create(ctx)
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(filepath.Join(s.dir, snap.Name))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	target := filepath.Join(dir, "restored")
	if err := RestoreBundle(ctx, f, target); err != nil {
		t.Fatal(err)
	}
	restored, err := config.Open(target)
	if err != nil {
		t.Fatal(err)
	}
	if c := restored.Read(); c.Downloads.Enabled || c.Server.FriendlyName != "Household" {
		t.Fatal("restore did not preserve effective policy and owner settings")
	}
	t.Setenv(operatorpolicy.DisableEnv, "")
	underlying, err := config.Read(target)
	if err != nil || !underlying.Downloads.Enabled {
		t.Fatalf("backup persisted policy override: %+v, %v", underlying.Downloads, err)
	}
}

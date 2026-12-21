package backup

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/store"
)

func TestDatabaseChangeReusesOnlyCurrentCompleteBackup(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	// Exercise the real SQLite pool and backup schema without migrating the
	// unrelated catalogue. The cluster setup tests cover the full schema.
	ceiling := store.KnownMigrations()
	for component := range ceiling {
		if component != "backup" {
			ceiling[component] = 0
		}
	}
	db, err := store.Open(store.WithMigrationCeiling(ctx, ceiling), dir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.ExecContext(ctx, "CREATE TABLE fixture_history(id INTEGER PRIMARY KEY)"); err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(dir, "config.json")
	writeConfig := func(name string) {
		t.Helper()
		if err := os.WriteFile(configPath, []byte(`{"server":{"friendlyName":"`+name+`"}}`), 0600); err != nil {
			t.Fatal(err)
		}
	}
	writeConfig("before")
	s := New(db, configPath, filepath.Join(dir, "backups"), 7)
	stopTracking := s.TrackRecentDatabaseBackups()
	defer stopTracking()

	last, err := s.Create(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if snap, err := s.CreateForDatabaseChange(ctx); err != nil || snap.Name != last.Name {
		t.Fatalf("unchanged manual backup should be reused: %q vs %q (%v)", snap.Name, last.Name, err)
	}

	wantNew := func() {
		t.Helper()
		snap, err := s.CreateForDatabaseChange(ctx)
		if err != nil || snap.Name == last.Name {
			t.Fatalf("need a fresh backup instead of %q, got %q: %v", last.Name, snap.Name, err)
		}
		last = snap
	}
	if _, err := db.ExecContext(ctx, "INSERT INTO fixture_history DEFAULT VALUES"); err != nil {
		t.Fatal(err)
	}
	wantNew()
	writeConfig("after")
	wantNew()
	if err := os.WriteFile(filepath.Join(dir, config.CredentialKeyFile), make([]byte, 32), 0600); err != nil {
		t.Fatal(err)
	}
	wantNew()
	if err := os.Remove(filepath.Join(s.dir, last.Name)); err != nil {
		t.Fatal(err)
	}
	wantNew()

	s.mu.Lock()
	recent := s.recent
	if recent != nil {
		recent.expires = time.Now().Add(-time.Second)
	}
	s.mu.Unlock()
	if recent == nil {
		t.Fatal("successful backup did not record its freshness")
	}
	wantNew()

	disconnected, cancel := context.WithCancel(ctx)
	cancel()
	if snap, err := s.createFreshSnapshot(disconnected); err != nil || snap.Name == "" {
		t.Fatalf("start-fresh backup after disconnect: %+v, %v", snap, err)
	}

	if err := s.Configure(ctx, Settings{SkipVault: true, Retain: 7}); err != nil {
		t.Fatal(err)
	}
	last, err = s.Create(ctx)
	if err != nil {
		t.Fatal(err)
	}
	wantNew()
}

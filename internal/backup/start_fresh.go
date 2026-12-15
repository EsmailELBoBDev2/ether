package backup

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"time"

	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/state"
	"github.com/braedonsaunders/ether/internal/store"
)

// These folders are managed by Ether under its data directory. Source media,
// externally configured folders, and the backup directory are left alone.
var freshDirectories = []string{
	"cache", "cache-fallback", "cache-nas-local", "blobcache", "seek-previews-v1",
	"plugin-viewer-data", "plugin-blob-storage", "client-resume", "recordings", "onair", "artwork",
}

var ErrFreshPeers = errors.New("Remove the other computers from this cluster before starting fresh.")
var ErrFreshPending = errors.New("Finish or cancel the pending recovery before starting fresh.")
var ErrFreshUnavailable = errors.New("Start fresh is unavailable on this server.")

type StartFreshResult struct {
	Snapshot string `json:"snapshot"`
}

func (s *Service) SetStartFresh(fn func(context.Context) (StartFreshResult, error)) {
	s.startFresh = fn
}

// RequestStartFresh saves the recovery snapshot and requests an offline
// copy of viewer state. The copy runs after playback and background writers
// have shut down so progress written during the backup is included.
func (s *Service) RequestStartFresh(ctx context.Context, cfg *config.Store, postgres bool) (StartFreshResult, error) {
	if !s.restoring.TryLock() {
		return StartFreshResult{}, ErrFreshPending
	}
	defer s.restoring.Unlock()
	dir := filepath.Dir(s.configPath)
	if p, err := ReadPending(dir); err != nil || p != nil {
		return StartFreshResult{}, ErrFreshPending
	}
	if s.restart == nil {
		return StartFreshResult{}, ErrFreshUnavailable
	}
	snap, err := s.Create(ctx)
	if err != nil {
		return StartFreshResult{}, fmt.Errorf("could not save the recovery backup: %w", err)
	}
	stage, err := os.MkdirTemp(dir, StagedPrefix+"fresh-")
	if err != nil {
		return StartFreshResult{}, err
	}
	keep := false
	defer func() {
		if !keep {
			_ = os.RemoveAll(stage)
		}
	}()
	schema := ""
	if postgres {
		schema = fmt.Sprintf("ether_fresh_%d", time.Now().UnixNano())
	}
	if err := cfg.WriteStartFreshConfig(filepath.Join(stage, "config.json"), schema); err != nil {
		return StartFreshResult{}, err
	}
	key, err := os.ReadFile(filepath.Join(dir, config.CredentialKeyFile))
	if err != nil {
		return StartFreshResult{}, err
	}
	if err := os.WriteFile(filepath.Join(stage, config.CredentialKeyFile), key, 0o600); err != nil {
		return StartFreshResult{}, err
	}
	p := Pending{Fresh: true, ExternalDatabase: postgres, Staged: filepath.Base(stage), Kind: "start_fresh", Source: snap.Name, BackupCreated: snap.Created}
	if err := RequestRestore(dir, p); err != nil {
		return StartFreshResult{}, err
	}
	if err := s.restart("start fresh", false); err != nil {
		_ = CancelPending(dir)
		return StartFreshResult{}, err
	}
	keep = true
	return StartFreshResult{Snapshot: snap.Name}, nil
}

var freshSchema = regexp.MustCompile(`^ether_fresh_[0-9]+$`)

var freshTables = map[string]bool{
	"auth_users": true, "auth_tokens": true, "auth_sessions": true, "auth_plex_defaults": true,
	"identity_links": true, "identity_directory_links": true, "identity_grants": true,
	"identity_refresh_families": true, "identity_refresh_tokens": true,
	"identity_viewer_times": true, "viewer_contact_info": true,
	"vela_profile_groups": true, "vela_profile_group_members": true, "vela_profile_pins": true, "vela_profile_sessions": true,
	"safety_policies": true, "safety_parents": true, "safety_parent_groups": true,
	"safety_watch_days": true, "libraries_seq": true, "safety_download_usage": true, "catalog_viewer_rules": true,
	"state_watch": true, "state_history": true, "state_continue_hidden": true, "state_fresh_titles": true,
	"state_history_events": true, "state_history_rank": true, "state_lifetime_events": true,
	"stats_device_registry": true, "stats_device_registry_counter": true,
}

// PrepareStartFresh builds the replacement against fresh migrations, leaving
// the previous database untouched for undo. PostgreSQL uses a separate
// namespace under the same connection and credentials.
func PrepareStartFresh(ctx context.Context, dir string, p Pending, nodeID string) error {
	if !validStagedName(p.Staged) {
		return ErrNoStaged
	}
	stage := filepath.Join(dir, p.Staged)
	old, err := config.Read(dir)
	if err != nil {
		return err
	}
	targetConfig, err := config.Read(stage)
	if err != nil {
		return err
	}
	sourceCfg := old.Database.Effective(os.Getenv)
	targetCfg := targetConfig.Database.Effective(os.Getenv)
	src, dialect, err := store.OpenWith(ctx, store.Options{DataDir: dir, Driver: sourceCfg.Driver, URL: sourceCfg.URL})
	if err != nil {
		return err
	}
	defer src.Close()
	postgres := dialect == store.Postgres
	if postgres != p.ExternalDatabase || postgres != targetCfg.IsPostgres() {
		return ErrFreshUnavailable
	}
	if sourceCfg.Clustered() {
		if err := checkFreshPeers(ctx, src, nodeID); err != nil {
			return err
		}
	}
	if postgres {
		name := targetCfg.ResetSchema
		if !freshSchema.MatchString(name) || name == sourceCfg.ResetSchema {
			return ErrFreshUnavailable
		}
		// A previous interrupted preparation may have left a private target.
		if _, err := src.ExecContext(ctx, `DROP SCHEMA IF EXISTS "`+name+`" CASCADE`); err != nil {
			return err
		}
		if _, err := src.ExecContext(ctx, `CREATE SCHEMA "`+name+`"`); err != nil {
			return err
		}
	} else {
		for _, name := range []string{"ether.db", "ether.db-wal", "ether.db-shm", "ether.db-journal"} {
			if err := os.Remove(filepath.Join(stage, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
	}
	dst, _, err := store.OpenWith(ctx, store.Options{DataDir: stage, Driver: targetCfg.Driver, URL: targetCfg.URL})
	if err != nil {
		return err
	}
	defer dst.Close()
	f, err := os.CreateTemp(stage, "viewer-state-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	var titles []state.FreshTitle
	if err := store.ExportSelectedLogical(ctx, src, f, freshTables, func(tx *sql.Tx) error {
		var err error
		titles, err = state.FreshTitles(ctx, tx)
		return err
	}); err != nil {
		return err
	}
	if _, err := f.Seek(0, 0); err != nil {
		return err
	}
	if err := store.ImportLogical(ctx, dst, f); err != nil {
		return err
	}
	if err := state.ParkFreshTitles(ctx, dst, titles); err != nil {
		return err
	}
	if !postgres {
		return store.CheckpointFull(ctx, dst)
	}
	return nil
}

func RecordStartFreshFailure(dir string, p Pending, cause error) error {
	if err := CancelPending(dir); err != nil {
		return err
	}
	return saveReport(dir, &Report{Status: "failed", Kind: p.Kind, Source: p.Source, BackupCreated: p.BackupCreated,
		RestoredAt: time.Now().UTC(), Error: cause.Error()})
}

// CheckFreshUndo refuses to switch either side of an undo away from a live
// multi-node cluster.
func CheckFreshUndo(ctx context.Context, dir string, p Pending, nodeID string) error {
	if !validStagedName(p.Staged) {
		return ErrNoStaged
	}
	for _, root := range []string{dir, filepath.Join(dir, filepath.FromSlash(p.Staged))} {
		c, err := config.Read(root)
		if err != nil {
			return err
		}
		d := c.Database.Effective(os.Getenv)
		if !d.IsPostgres() {
			return ErrFreshUnavailable
		}
		if !d.Clustered() {
			continue
		}
		db, _, err := store.OpenWith(ctx, store.Options{Driver: d.Driver, URL: d.URL})
		if err != nil {
			return err
		}
		err = checkFreshPeers(ctx, db, nodeID)
		db.Close()
		if err != nil {
			return err
		}
	}
	return nil
}

func checkFreshPeers(ctx context.Context, db *sql.DB, nodeID string) error {
	var others int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM cluster_nodes WHERE id<>?`, nodeID).Scan(&others); err != nil {
		return err
	}
	if others != 0 {
		return ErrFreshPeers
	}
	return nil
}

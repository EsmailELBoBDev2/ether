package app

import (
	"context"
	"errors"
	"os"

	"github.com/braedonsaunders/ether/internal/atomicfile"
	"github.com/braedonsaunders/ether/internal/livestat"
	"github.com/braedonsaunders/ether/internal/store"
)

const upgradeSpaceSuffix = ".upgrade-space-pending"

func (a *App) prepareUpgradeSpace(ctx context.Context, path string) {
	marker := path + upgradeSpaceSuffix
	_, err := os.Stat(marker)
	if err != nil && !store.OnlineUpgrade(ctx, a.db).Pending() && !store.MigrationScanPending(path) {
		return
	}
	a.upgradeSpacePending.Store(true)
	// A small marker keeps reclamation due after a restart even when disk
	// pressure prevented a pre-upgrade backup from being written.
	if err != nil {
		if err := atomicfile.Write(marker, nil, 0o600); err != nil {
			a.log.Warn("database: could not remember post-upgrade space cleanup", "err", err)
		}
	}
}

func (a *App) releaseUpgradeSpace(ctx context.Context, path string) error {
	pending, err := store.UpgradeCopiesPending(ctx, a.db)
	if err != nil || pending {
		return err
	}
	if _, err := store.ReleaseFreePages(store.MaintenanceWrite(ctx), a.db); err != nil {
		return err
	}
	checkpointed, err := store.CheckpointUpgradeSpace(ctx, a.db)
	if err != nil || !checkpointed {
		return err
	}
	if err := os.Remove(path + upgradeSpaceSuffix); err != nil && !errors.Is(err, os.ErrNotExist) {
		a.log.Warn("database: could not clear post-upgrade space cleanup marker", "err", err)
	}
	a.upgradeSpacePending.Store(false)
	if bytes, err := livestat.Size(path); err == nil {
		a.log.Info("database: returned free space after the upgrade", "database_bytes", bytes)
	}
	a.publishDashboard()
	return nil
}

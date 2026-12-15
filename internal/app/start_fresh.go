package app

import (
	"context"
	"errors"
	"time"

	"github.com/braedonsaunders/ether/internal/backup"
	"github.com/braedonsaunders/ether/internal/cluster"
	"github.com/braedonsaunders/ether/internal/state"
)

func (a *App) requestStartFresh(ctx context.Context) (backup.StartFreshResult, error) {
	if a.backups == nil || !a.cfg.Read().SetupComplete || a.deployment != nil {
		return backup.StartFreshResult{}, backup.ErrFreshUnavailable
	}
	if a.clustered() {
		nodes, err := a.cluster.AllNodes(ctx)
		if err != nil {
			return backup.StartFreshResult{}, err
		}
		for _, node := range nodes {
			if node.ID != a.cluster.Self().ID {
				return backup.StartFreshResult{}, backup.ErrFreshPeers
			}
		}
	}
	return a.backups.RequestStartFresh(ctx, a.cfg, a.dbConfig.IsPostgres())
}

func (a *App) prepareStartFresh(ctx context.Context, p backup.Pending) error {
	if a.deployment != nil {
		return backup.ErrFreshUnavailable
	}
	id, err := cluster.LoadIdentity(a.opts.DataDir)
	if err != nil {
		return err
	}
	if p.Kind == "start_fresh" {
		return backup.PrepareStartFresh(ctx, a.opts.DataDir, p, id.ID)
	}
	if p.ExternalDatabase {
		return backup.CheckFreshUndo(ctx, a.opts.DataDir, p, id.ID)
	}
	return nil
}

func (a *App) restoreFreshWatchState(ctx context.Context) {
	tick := time.NewTicker(10 * time.Second)
	defer tick.Stop()
	for {
		pending, err := state.AttachFreshTitles(ctx, a.db)
		if err != nil && !errors.Is(err, context.Canceled) {
			a.log.Warn("Could not restore waiting watch state", "error", err)
		}
		if err == nil && !pending {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

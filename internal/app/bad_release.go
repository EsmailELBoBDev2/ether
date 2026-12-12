package app

import (
	"context"
	"time"

	"github.com/braedonsaunders/ether/internal/clusterbus"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/playback"
	"github.com/braedonsaunders/ether/internal/resolver"
)

func (a *App) connectBadReleaseBus() {
	a.badReleaseBus = clusterbus.NewInvalidator(a.clusterNode(), "bad-release", a.log, func(_ context.Context, ids []string, _ bool) {
		for _, id := range ids {
			a.queueBadRelease(id)
		}
	})
	a.closers = append(a.closers, a.badReleaseBus.Close)
}

func (a *App) blockBadRelease(ctx context.Context, req resolver.BlockRequest, reason string) (resolver.BlockEntry, error) {
	if reason == "" {
		reason = "Blocked from Activity"
	}
	entry, err := a.resolver.Block(ctx, req, reason)
	if err != nil {
		return entry, err
	}
	if err := a.resolver.ForgetReleasePicks(ctx, req.ReleaseID); err != nil {
		a.log.Warn("forget blocked release choices", "release", req.ReleaseID, "err", err)
	}
	if entry.TitleKey != 0 {
		if a.catalog != nil {
			if title, err := a.catalog.Get(ctx, entry.TitleKey); err == nil && title != nil {
				if err := a.resolver.Forget(ctx, title); err != nil {
					a.log.Warn("forget blocked release search", "release", req.ReleaseID, "err", err)
				}
			}
		}
		if a.playback != nil {
			a.playback.InvalidateTitleEverywhere(entry.TitleKey)
		}
	}
	if svc := a.problemsService(); svc != nil {
		if err := svc.ResolveReleaseReport(ctx, req.ReleaseID); err != nil {
			a.log.Warn("resolve viewer report", "release", req.ReleaseID, "err", err)
		}
	}
	a.queueBadRelease(req.ReleaseID)
	a.badReleaseBus.Notify(req.ReleaseID)
	return entry, nil
}

// queueBadRelease runs on demand on each playback/cache node after a block.
func (a *App) queueBadRelease(id string) {
	if _, running := a.badReleaseJobs.LoadOrStore(id, struct{}{}); running {
		return
	}
	if !a.background.Start(func(ctx context.Context) {
		defer a.badReleaseJobs.Delete(id)
		blocked, err := a.resolver.OwnerReleaseBlocked(ctx, id)
		if err != nil || !blocked {
			return
		}
		if a.playback != nil {
			switchCtx, cancel := context.WithTimeout(ctx, 10*time.Minute)
			a.playback.SwitchOffRelease(switchCtx, id)
			cancel()
		}
		if a.cache == nil {
			return
		}
		ticker := time.NewTicker(5 * time.Second)
		defer ticker.Stop()
		for {
			blocked, err := a.resolver.OwnerReleaseBlocked(ctx, id)
			if err == nil && (!blocked || a.clearBlockedBytes(ctx, id)) {
				return
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}) {
		a.badReleaseJobs.Delete(id)
	}
}

func (a *App) clearBlockedBytes(ctx context.Context, id string) bool {
	if a.playback != nil {
		for _, sessions := range [][]*core.PlaySession{a.playback.Sessions(), a.playback.RemoteSessions(ctx)} {
			for _, s := range sessions {
				if s.SourceReleaseID() == id {
					return false
				}
			}
		}
	}
	// Cache eviction still honors all live playback and writer pins.
	if a.cache.Unpin(id, "owner") != nil ||
		a.cache.Unpin(id, playback.PinReasonInProgress) != nil ||
		a.cache.ClearUnpinned(id) != nil {
		return false
	}
	a.memoryCache.RemoveRelease(id)
	return true
}

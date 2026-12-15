package app

import (
	"context"
	"time"

	"github.com/braedonsaunders/ether/internal/agent/tools"
	"github.com/braedonsaunders/ether/internal/cluster"
	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/extend"
	"github.com/braedonsaunders/ether/internal/safety"
	"github.com/braedonsaunders/ether/internal/store"
)

const liveTVPlacementLock = "live-tv-placement"

func (a *App) buildLiveTVRole(ctx context.Context, cfg config.Config) error {
	var err error
	if a.safety, err = safety.New(ctx, a.db); err != nil {
		return err
	}
	defer func() {
		a.closers = append(a.closers, a.safety.Close)
		if a.users != nil {
			a.closers = append(a.closers, a.users.Close)
		}
	}()
	a.libProfiles = newLibraryProfiles(a)
	a.applyOutbound(cfg)
	cfg.Cache = cfg.EffectiveCache()
	for _, build := range []func(context.Context, config.Config) error{
		a.buildCatalogue,
		a.buildIdentity,
		a.buildSessionEvents,
		a.buildPersonalization,
		a.buildSources,
		a.buildPlayback,
	} {
		if err := build(ctx, cfg); err != nil {
			return err
		}
	}
	a.safety.SetCatalogPolicy(a.catalog.VisibleForViewer, a.catalog.DiscoveryVisibleForViewer)
	a.safety.SetOwnerTags(a.catalog)
	a.buildUploadBudget()
	a.buildLoudness()
	if err := a.buildLiveTV(); err != nil {
		return err
	}
	a.extendRT = &extendRuntime{registry: extend.New(), tools: tools.NewCatalogue()}
	a.pluginsRT, err = a.buildPlugins(ctx, cfg)
	if err != nil {
		return err
	}
	a.buildDVRLibrary(ctx)
	if a.livetv != nil {
		a.liveTVOwnerHandler = a.livetv.Handler()
		a.liveTVOnAirHandler = a.onair.Handler()
	}
	a.cfg.SetNotifier(a.cluster)
	if a.deployment.autoManaged {
		return a.buildAutoSpecialistPrivate(ctx, cfg)
	}
	if err := a.buildPrivateCredentials(); err != nil {
		return err
	}
	return a.buildClusterPlayback(ctx, cfg)
}

func (a *App) liveTVWorkAllowed() bool {
	if !a.clustered() {
		return true
	}
	return a.liveTVWorker.Load() && !a.dbAvail.Down()
}

func (a *App) liveTVWanted() (wanted, dedicated bool) {
	cfg := a.cfg.Get()
	if cfg.LiveTV.NodeID == "" {
		return cfg.Server.NodeRoles.FullServer(), false
	}
	return cfg.Server.NodeRoles.Has(config.RoleLiveTV) && cfg.LiveTV.NodeID == a.cluster.Self().ID, true
}

// The default mode allows the existing local service on each full server. A
// dedicated worker takes the same lock exclusively, after those workers drain.
// Neither draining nor losing the chosen node removes the saved placement.
func (a *App) startLiveTVPlacement(ctx context.Context) func() {
	if !a.clustered() || a.livetv == nil {
		return func() {}
	}
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		var unlock func()
		stop := func() {
			if unlock == nil {
				return
			}
			a.liveTVWorker.Store(false)
			a.onair.SetEnabled(false)
			a.livetv.ReconcileEnabled()
			unlock()
			unlock = nil
		}
		defer stop()
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			wanted, dedicated := a.liveTVWanted()
			if !wanted || a.dbAvail.Down() {
				stop()
			} else if unlock == nil {
				try := store.TrySharedSessionLock
				if dedicated {
					try = store.TrySessionLock
				}
				attempt, cancel := context.WithTimeout(ctx, time.Second)
				release, acquired, err := try(attempt, a.db, liveTVPlacementLock)
				cancel()
				if err == nil && acquired {
					unlock = release
					a.liveTVWorker.Store(true)
					a.livetv.ReconcileEnabled()
					a.onair.SetEnabled(a.livetv.Enabled())
					if pg, ok := a.cluster.(*cluster.Postgres); ok {
						pg.Beat()
					}
				}
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	return func() { cancel(); <-done }
}

package app

import (
	"context"
	"errors"
	"time"

	"github.com/braedonsaunders/ether/internal/availability"
	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/newznab"
	"github.com/braedonsaunders/ether/internal/plugins"
	"github.com/braedonsaunders/ether/internal/plugins/adapters"
	"github.com/braedonsaunders/ether/internal/store"
)

func (a *App) buildAvailability(upgradeState func() availability.FeedUpgradeState) error {
	if a.resolver != nil {
		a.catalog.SetPlaybackPins(a.resolver.HasPlaybackPin)
	}
	if a.opts.fixtureDisableAvailability {
		return nil
	}

	const discoveryDemandTopic = "availability.discovery-demand"
	var reportDiscoveryDemand func(context.Context)
	if a.clustered() {
		reportDiscoveryDemand = func(ctx context.Context) {
			if a.cluster.IsLeader() {
				return
			}
			if err := a.cluster.Publish(ctx, discoveryDemandTopic, nil); err != nil && ctx.Err() == nil {
				a.log.Debug("availability discovery demand publish failed", "error", err)
			}
		}
	}
	s, err := availability.New(availability.Deps{FeedUpgradeState: upgradeState, Clustered: a.clustered(), DB: a.db, Config: a.cfg.Read, ConfigGeneration: a.cfg.Generation, Feeds: a.indexers, Catalog: a.catalog, Validator: a.resolver,
		CacheCheck: a.debrid.CheckCached, CacheCheckFiles: a.debrid.CheckCachedFiles, CachedRelease: a.debrid.KnownCachedRelease, PackFiles: a.debrid.CachedPackMatcher, Search: func(ctx context.Context, req core.SearchRequest) ([]core.Release, error) {
			if a.indexers == nil {
				return nil, nil
			}
			return a.indexers.Search(core.WithCachedIndexerSearch(ctx), req)
		}, Active: func() bool { return len(a.playback.Sessions()) > 0 },
		Seal: func(raw string) (string, error) { return a.cfg.Seal("availability-release", []byte(raw)) },
		Open: func(raw string) (string, error) {
			b, e := a.cfg.Unseal("availability-release", raw)
			return string(b), e
		},
		Logger:                a.log.With("component", "availability"),
		ReportDiscoveryDemand: reportDiscoveryDemand,
		// Section and home loads can start policy seeding, then read the
		// published and provisional evidence while the worker runs.
		Async: true,
		// Background requests to one indexer stay at least this far apart.
		Pace: 3 * time.Second,
	})
	a.availability = s
	a.availabilityLive.Store(s)
	if err == nil {
		a.closers = append(a.closers, s.Close)
		if reportDiscoveryDemand != nil {
			a.closers = append(a.closers, a.cluster.Subscribe(discoveryDemandTopic, func([]byte) {
				if a.cluster.IsLeader() {
					s.RequestDiscoverySeed()
				}
			}))
		}
	}
	return err
}

// The additive schema follows normal startup deferral. The data upgrade
// waits separately while old peers still read and write the shared evidence.
func (a *App) upgradeAvailabilityFeeds(ctx context.Context) (availability.FeedUpgradeState, error) {
	state := availability.FeedUpgradeComplete
	done, err := availability.FeedPolicyMigrated(ctx, a.db)
	if err != nil || done {
		return state, err
	}
	if a.clustered() && store.DialectOf(a.db) == store.Postgres {
		gate := olderNodesGate(a.cluster.Self().ID, clusterLiveAfter, time.Now)
		if err := gate(ctx, a.db, []string{"availability/14"}); err != nil {
			if errors.Is(err, store.ErrMigrationDeferred) {
				firstResults, err := availability.FirstResultFingerprintsActive(ctx, a.db)
				if firstResults {
					return availability.FeedUpgradeWaitingForFirstResultPeers, err
				}
				return availability.FeedUpgradeWaitingForPeers, err
			}
			return state, err
		}
	}
	err = a.withStartupMigrationLock(ctx, func() error {
		done, err := availability.FeedPolicyMigrated(ctx, a.db)
		if err != nil || done {
			return err
		}
		saved := a.cfg.Read()
		records, inventoryErr := plugins.LoadSourceUpgradeRecords(ctx, a.db, a.cfg)
		if inventoryErr != nil {
			a.log.Warn("Some add-on sources could not be read for the availability upgrade; they will retry on restart", "error", inventoryErr)
		}
		indexers := make([]config.Indexer, 0, len(saved.Indexers))
		for _, row := range saved.Indexers {
			indexers = append(indexers, saved.IndexerWithProwlarrKey(row))
		}
		addons := adapters.PluginSourceRows(records, saved.PluginIndexers, true)
		indexers = adapters.OrderSourceRows(indexers, addons)
		if err := availability.MigrateFeedGenerations(ctx, a.db, newznab.FeedGenerationUpgrades(indexers)); err != nil {
			return err
		}
		// A failed plugin host can omit active feeds from the old policy
		// input even when their persisted records were readable.
		complete := inventoryErr == nil && (a.pluginsRT != nil || len(addons) == 0)
		if !complete {
			state = availability.FeedUpgradePolicyPending
			return nil
		}
		return availability.MigrateFeedPolicy(ctx, a.db, saved, a.indexers.FeedSourcesForUpgrade())
	})
	return state, err
}

func (a *App) discoveredReleases(ctx context.Context, t *core.Title) []core.Release {
	if a.availability == nil {
		return nil
	}
	return a.availability.Candidates(ctx, t)
}
func (a *App) beginReleaseObservation(ctx context.Context, t *core.Title, r core.Release) func(context.Context, core.Release) error {
	if a.availability == nil {
		return nil
	}
	return a.availability.BeginObservation(ctx, t, r)
}

func (a *App) invalidatePinVisibility() {
	if a.catalog != nil {
		a.catalog.InvalidatePlaybackPinVisibility()
	}
	if a.availability != nil {
		a.availability.InvalidateTitleMatches()
	}
}

func (a *App) invalidateRelease(ctx context.Context, id string) {
	if a.availability != nil {
		a.availability.Invalidate(ctx, id)
	}
}

func (a *App) observeSearch(ctx context.Context, t *core.Title, rs []core.Release) error {
	if a.availability != nil {
		return a.availability.RecordSearch(ctx, t, rs)
	}
	return nil
}

func (a *App) revealTitleSeason(key core.RatingKey) {
	if a.availability != nil {
		a.availability.RevealTitleSeason(key)
	}
}

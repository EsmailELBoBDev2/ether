package app

import (
	"context"
	"errors"
	"time"

	"github.com/braedonsaunders/ether/internal/admin"
	artworkservice "github.com/braedonsaunders/ether/internal/artwork/service"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/mediux"
	"github.com/braedonsaunders/ether/internal/store"
)

func (m *ownerMediUX) Sync(ctx context.Context, owner int64, id string) (any, error) {
	app, count, conflicts, err := m.sync(ctx, owner, id, false)
	if conflicts == nil {
		conflicts = []artworkservice.MediUXConflict{}
	}
	return map[string]any{"application": mediuxApplicationWire(app), "changed": count, "conflicts": conflicts}, err
}

func (m *ownerMediUX) sync(ctx context.Context, owner int64, id string, automatic bool) (artworkservice.MediUXApplication, int, []artworkservice.MediUXConflict, error) {
	if m.app.cfg.Read().MediUX.Disabled {
		return artworkservice.MediUXApplication{}, 0, nil, admin.ErrMediUXDisabled
	}
	art := m.app.artwork
	app, err := art.ReadMediUXApplication(ctx, owner, id)
	if err != nil {
		return app, 0, nil, err
	}
	if !app.SyncAvailable() || automatic && !app.AutoSync {
		return app, 0, nil, core.ErrUnsupported
	}
	set, err := m.client.Set(ctx, app.Set)
	if err != nil {
		return app, 0, nil, err
	}
	assets, err := m.resolve(ctx, owner, app.Target, set)
	if err != nil {
		return app, 0, nil, err
	}
	selected, conflicts := mediuxSyncSelection(app, assets)
	images, err := m.download(ctx, selected)
	if err != nil {
		return app, 0, nil, err
	}
	if m.app.cfg.Read().MediUX.Disabled {
		return app, 0, nil, admin.ErrMediUXDisabled
	}
	updated, count, edits, err := art.SyncMediUX(ctx, owner, id, set.Header, images, automatic)
	return updated, count, append(conflicts, edits...), err
}

// A sync can update a chosen slot or add a newly discovered season or episode
// in a chosen show and category. It never opts a boxset into additional titles.
func mediuxSyncSelection(app artworkservice.MediUXApplication, assets []artworkservice.MediUXPreviewAsset) ([]artworkservice.MediUXPreviewAsset, []artworkservice.MediUXConflict) {
	old := make(map[string]artworkservice.MediUXAppliedAsset, len(app.Assets))
	slots := make(map[artworkservice.MediUXSlot]bool, len(app.Assets)+len(app.Excluded))
	for _, slot := range app.Excluded {
		slots[slot] = true
	}
	active := make(map[artworkservice.MediUXSyncGroup]bool)
	for _, asset := range app.Assets {
		old[asset.ID] = asset
		slots[artworkservice.MediUXSlot{Target: asset.Key, Kind: asset.Source.Kind}] = true
		if asset.Status == "applied" {
			active[asset.SyncGroup()] = true
		}
	}
	var selected []artworkservice.MediUXPreviewAsset
	var conflicts []artworkservice.MediUXConflict
	for _, asset := range assets {
		if asset.Block != "" {
			continue
		}
		if prev, ok := old[asset.ID]; ok {
			switch {
			case prev.Status == "edited_after":
				conflicts = append(conflicts, artworkservice.MediUXConflict{AssetID: asset.ID, Reason: "edited_after"})
			case prev.Status == "applied" && prev.Source.Art.ID != asset.Source.Art.ID:
				asset.Version = prev.Version
				selected = append(selected, asset)
			}
			continue
		}
		if asset.Source.Kind != mediux.SeasonPoster && asset.Source.Kind != mediux.TitleCard {
			continue
		}
		key := artworkservice.MediUXSlot{Target: asset.Key, Kind: asset.Source.Kind}
		if active[asset.SyncGroup()] && !slots[key] {
			if asset.Version != "" {
				conflicts = append(conflicts, artworkservice.MediUXConflict{AssetID: asset.ID, Reason: "edited_after"})
				continue
			}
			slots[key] = true
			selected = append(selected, asset)
		}
	}
	return selected, conflicts
}

func (m *ownerMediUX) runSync(ctx context.Context) {
	timer := time.NewTimer(10 * time.Minute)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		if m.app.artwork.OwnerEnabled == nil || m.app.artwork.OwnerEnabled() {
			m.syncDue(store.WithBackgroundDB(ctx))
		}
		timer.Reset(10 * time.Minute)
	}
}

func (m *ownerMediUX) syncDue(ctx context.Context) {
	ctx, finish, err := m.BeginRemote(ctx)
	if err != nil {
		return // Paused; leave due applications available for the next enabled pass.
	}
	defer finish()
	jobs, err := m.app.artwork.DueMediUX(ctx)
	if err != nil {
		if ctx.Err() == nil {
			m.app.log.Warn("Could not read scheduled MediUX updates", "error", err)
		}
		return
	}
	for _, job := range jobs {
		if ctx.Err() != nil {
			return
		}
		jobCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		_, _, _, err := m.sync(jobCtx, job.Owner, job.ID, true)
		cancel()
		if err != nil && ctx.Err() == nil && !errors.Is(err, core.ErrUnsupported) && !errors.Is(err, admin.ErrMediUXDisabled) {
			m.app.log.Warn("Could not update MediUX artwork", "application", job.ID, "error", err)
		}
	}
}

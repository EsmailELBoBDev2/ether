package app

import (
	"context"
	"errors"

	"github.com/braedonsaunders/ether/internal/core"
)

// A policy write is the upgrade path too. Until this generation exists the
// request uses the live SQL predicate to preserve complete, authorized rows.
func (a *App) publishViewerPluginShelfAdmission(ctx context.Context, viewerID int64) {
	if a.pluginsRT == nil || a.catalog == nil || a.safety == nil || a.users == nil {
		return
	}
	viewer, err := a.users.PolicyUser(ctx, viewerID)
	if err != nil || viewer == nil {
		if errors.Is(err, core.ErrNotFound) {
			a.removeViewerPluginShelfAdmission(ctx, viewerID)
		}
		return
	}
	err = a.refreshViewerPluginShelfAdmission(ctx, viewer)
	if err != nil {
		a.log.Warn("publish plugin shelf policy", "viewer", viewerID, "err", err)
	}
}

func (a *App) refreshViewerPluginShelfAdmission(ctx context.Context, viewer *core.User) error {
	adapter := a.pluginsRT.kindCatalog
	libs, err := adapter.Libraries(ctx)
	if err != nil {
		return err
	}
	policy := (surfaceViewerPolicy{app: a}).PluginTitleCataloguePolicy(viewer)
	policy.RatingCap = viewer.MaxContentRating
	policy.BlockedGenres, _ = a.safety.BrowseBlocks(viewer)
	policy.Movie = a.safety.BrowseShareFilter(viewer, core.TypeMovie)
	policy.Show = a.safety.BrowseShareFilter(viewer, core.TypeShow)
	for _, lib := range libs {
		if lib.Source == core.LibraryPlugin && viewer.AllowsLibrary(lib.ID) && adapter.IsPluginLibraryActive(ctx, lib) {
			if err := adapter.PublishViewerShelfAdmission(ctx, lib, viewer.ID, policy); err != nil {
				return err
			}
		}
	}
	return nil
}

func (a *App) removeViewerPluginShelfAdmission(ctx context.Context, viewerID int64) {
	if a.pluginsRT != nil && a.pluginsRT.pluginitems != nil {
		if err := a.pluginsRT.pluginitems.RemoveShelfAdmissionViewer(ctx, viewerID); err != nil {
			a.log.Warn("remove plugin shelf policy", "viewer", viewerID, "err", err)
		}
	}
}

package app

import (
	"context"
	"sync"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/experience"
	"github.com/braedonsaunders/ether/internal/mediaservers"
)

// newStepAsideFor uses only the servers that apps on this surface can see.
func (a *App) newStepAsideFor(protocol core.Protocol) *experience.StepAside {
	if a == nil || (protocol != "plex" && !mediaservers.Supported(protocol)) {
		return nil
	}
	var mu sync.Mutex
	var cachedRev uint64
	var cachedHeld experience.StepAsideHeld

	sa := experience.NewStepAside(experience.StepAsideOptions{
		StartRefresh: a.background.start,
		Held: func() experience.StepAsideHeld {
			if protocol != "plex" {
				return a.mediaServers.Held(protocol)
			}
			if a.plexServers == nil {
				return experience.StepAsideHeld{}
			}
			snap := a.plexServers.Held()
			if snap.Empty() {
				return experience.StepAsideHeld{}
			}
			mu.Lock()
			defer mu.Unlock()
			if cachedRev == snap.Rev {
				return cachedHeld
			}
			shows := make([]core.RatingKey, 0, len(snap.Shows))
			for k := range snap.Shows {
				shows = append(shows, k)
			}
			cachedRev = snap.Rev
			cachedHeld = experience.StepAsideHeld{
				Rev:      snap.Rev,
				Movies:   snap.Movies,
				Episodes: snap.Episodes,
				Shows:    shows,
			}
			return cachedHeld
		},
		AiredEpisodes: func(ctx context.Context, shows []core.RatingKey) (map[core.RatingKey][]core.RatingKey, error) {
			if a.catalog == nil {
				return nil, nil
			}
			return a.catalog.AiredShowEpisodes(ctx, shows)
		},
		WriteGeneration: func() uint64 {
			if a.catalog == nil {
				return 0
			}
			return a.catalog.WriteGeneration()
		},
		State: a.state,
		Sessions: func() []*core.PlaySession {
			if a.playback == nil {
				return nil
			}
			return a.playback.Sessions()
		},
	})
	sa.Prime()
	return sa
}

// mediaServerFilter uses indexed membership with only the viewer's in-progress
// titles as arguments, regardless of the connected servers' library sizes.
func (a *App) mediaServerFilter(ctx context.Context, f core.Filter, stepAside *experience.StepAside, protocol core.Protocol) core.Filter {
	if rev := a.mediaServers.IndexRevision(); rev != 0 && stepAside.Active() {
		f.StepAsideProtocol, f.StepAsideRevision = protocol, rev
		f.StepAsideKeepKeys = stepAside.ProgressKeys(ctx, core.CatalogViewerID(ctx))
	}
	return f
}

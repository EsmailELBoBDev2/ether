package app

import (
	"context"
	"time"

	"github.com/braedonsaunders/ether/internal/frontend"
)

// seasonFor returns the seasonal occasion a surface shows for a viewer
// (0 for server-wide surfaces), or nil.
func (a *App) seasonFor(ctx context.Context, viewerID int64, surface string) any {
	if a.pluginsRT == nil || a.pluginsRT.mgr == nil {
		return nil
	}
	if s := a.pluginsRT.mgr.ActiveSeason(ctx, viewerID, surface); s != nil {
		return s
	}
	return nil
}

// serverInstallDate is when the owner account was created: the day this
// server was set up. Zero before setup.
func (a *App) serverInstallDate(ctx context.Context) time.Time {
	if a.users == nil {
		return time.Time{}
	}
	owner, err := a.users.Owner(ctx)
	if err != nil || owner == nil {
		return time.Time{}
	}
	return owner.CreatedAt
}

// frontendSeason adapts the plugin season engine to frontend.Host.
func (a *App) frontendSeason(ctx context.Context, viewerID int64, surface string) *frontend.Season {
	if a.pluginsRT == nil || a.pluginsRT.mgr == nil {
		return nil
	}
	s := a.pluginsRT.mgr.ActiveSeason(ctx, viewerID, surface)
	if s == nil {
		return nil
	}
	return &frontend.Season{ID: s.ID, Name: s.Name, Accent: s.Accent, CSS: s.CSS, Greeting: s.Greeting, Key: s.Key}
}

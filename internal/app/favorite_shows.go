package app

import (
	"context"

	"github.com/braedonsaunders/ether/internal/core"
)

// favoriteShowsFor reports which of the given series are the viewer's
// favourites. Continue Watching asks about its own candidates' series only to
// order them; every candidate still passes the row's visibility check after,
// so membership alone is enough and no favourite is reread or reauthorized
// here. One bounded statement, whatever the favourites list or library size.
func (a *App) favoriteShowsFor(ctx context.Context, viewer *core.User, shows []core.RatingKey) (map[core.RatingKey]bool, error) {
	if a.favorites == nil || viewer == nil || len(shows) == 0 {
		return map[core.RatingKey]bool{}, nil
	}
	return a.favorites.TitleMembership(ctx, viewer.ID, shows)
}

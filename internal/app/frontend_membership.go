package app

import (
	"context"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/favorites"
	"github.com/braedonsaunders/ether/internal/frontend"
)

func (a *App) favoriteMembership(ctx context.Context, viewer *core.User, key core.RatingKey) (frontend.Membership, error) {
	if a.favorites == nil {
		return frontend.Membership{}, core.ErrNotAvailable
	}
	present, at, err := a.favorites.Membership(ctx, viewer, favorites.Subject{Kind: favorites.KindTitle, ID: key.String()})
	return frontend.Membership{Present: present, AddedAt: at}, err
}

func (a *App) watchlistMembership(ctx context.Context, viewer *core.User, key core.RatingKey) (frontend.Membership, error) {
	if a.watchlist == nil {
		return frontend.Membership{}, core.ErrNotAvailable
	}
	present, at, err := a.watchlist.Membership(ctx, viewer.ID, key)
	return frontend.Membership{Present: present, AddedAt: at}, err
}

func (a *App) watchlistPage(ctx context.Context, viewer *core.User, offset, limit int, language string) (frontend.PersonalListPage, error) {
	if a.watchlist == nil {
		return frontend.PersonalListPage{}, core.ErrNotAvailable
	}
	return a.watchlist.MembershipPage(ctx, viewer, offset, limit, language)
}

func (a *App) notInterestedKeysPage(ctx context.Context, viewer *core.User, offset, limit int) ([]core.RatingKey, bool, error) {
	entries, more, err := a.notInterested.EntriesPage(ctx, viewer, offset, limit)
	if err != nil {
		return nil, false, err
	}
	keys := make([]core.RatingKey, 0, len(entries))
	for _, entry := range entries {
		keys = append(keys, entry.Key)
	}
	return keys, more, nil
}

func (a *App) notInterestedEntry(ctx context.Context, viewer *core.User, key core.RatingKey) (frontend.NotInterestedEntry, error) {
	entry, err := a.notInterested.Entry(ctx, viewer, key)
	return frontend.NotInterestedEntry{Key: entry.Key, AddedAt: entry.AddedAt}, err
}

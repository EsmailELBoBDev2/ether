package cachefill

import (
	"context"
	"errors"
	"sort"
	"time"

	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/core"
)

// WarmIntent is created only by a watchlist add or first availability event.
// Acknowledging an intent never changes watch state or watchlist membership.
type WarmIntent struct {
	UserID int64
	User   core.User
	Key    core.RatingKey
	Added  time.Time
}

func (m *Manager) watchlistCandidates(ctx context.Context, _ config.Cache, intents []WarmIntent) ([]candidate, error) {
	var out []candidate
	if m.deps.State == nil {
		return out, nil
	}
	now := m.deps.Now()
	for _, intent := range intents {
		if intent.User.ID <= 0 {
			m.finishIntent(ctx, intent)
			continue
		}
		history, err := m.deps.State.History(ctx, intent.User.ID, time.Time{}, 2000)
		if err != nil {
			return nil, err
		}
		progress, err := m.deps.State.InProgress(ctx, intent.User.ID, 200)
		if err != nil {
			return nil, err
		}
		root := m.episodePosition(ctx, intent.Key).show
		if root == 0 {
			continue
		}
		active := false
		activeSince := now.Add(-7 * 24 * time.Hour)
		pos := cursor{}
		// Explicit watchlist requests may continue from imported history.
		horizon := time.Time{}
		setCursor := func(key core.RatingKey, at time.Time, resume bool) {
			if root.Kind() != core.KindShow || key.Kind() != core.KindEpisode || at.After(now) {
				return
			}
			p := m.episodePosition(ctx, key)
			c := cursor{key: key, at: at, resume: resume, position: p}
			if p.show == root && c.preferredTo(pos, horizon, now) {
				pos = c
			}
		}
		for _, h := range history {
			if !h.ViewedAt.Before(activeSince) && !h.ViewedAt.After(now) {
				active = true
			}
			if h.Completed {
				setCursor(h.Key, h.ViewedAt, false)
			}
		}
		for _, p := range progress {
			at := watchTime(p)
			if !at.Before(activeSince) && !at.After(now) {
				active = true
			}
			setCursor(p.Key, at, true)
		}
		if !active {
			m.finishIntent(ctx, intent)
			continue
		}
		// A primary-key range lookup includes old/imported watch state even when
		// it has fallen outside the bounded recent-history window.
		if root.Kind() == core.KindShow && m.deps.WatchlistPosition != nil {
			st, err := m.deps.WatchlistPosition(ctx, intent.User.ID, root)
			if err != nil {
				return nil, err
			}
			setCursor(st.Key, watchTime(st), st.ViewOffset > 0)
		}
		title, err := m.deps.Catalog.CachedTitle(ctx, root)
		if err != nil || title == nil {
			if title == nil && (err == nil || errors.Is(err, core.ErrNotFound)) {
				m.finishIntent(ctx, intent)
			}
			continue
		}
		if title.Adult || !title.IsReleased(now) || (m.deps.Allowed != nil && !m.deps.Allowed(&intent.User, title)) {
			m.finishIntent(ctx, intent)
			continue
		}
		if title.Type == core.TypeShow {
			title, err = m.watchlistEpisode(ctx, *title, pos, intent.User.ID, now)
			if err != nil {
				return nil, err
			}
			if title == nil {
				m.finishIntent(ctx, intent)
				continue
			}
		}
		if title.Type != core.TypeMovie && title.Type != core.TypeEpisode {
			continue
		}
		out = append(out, candidate{Title: *title, priority: 1, intent: &intent, Selection: Selection{Key: title.Key, Title: displayTitle(*title), Type: title.Type, Reason: "Watchlist", ReasonCodes: []string{"watchlist"}}})
	}
	return out, nil
}

// watchlistEpisode walks the released episodes of this one show. A fully
// watched batch moves the search forward without consuming the intent.
func (m *Manager) watchlistEpisode(ctx context.Context, show core.Title, pos cursor, userID int64, now time.Time) (*core.Title, error) {
	seasons, err := m.showSeasons(ctx, show.Key)
	if err != nil {
		return nil, err
	}
	state, canFilter := m.deps.State.(interface {
		GetMany(context.Context, int64, []core.RatingKey) (map[core.RatingKey]core.WatchStatus, error)
	})
	const pageSize = 24
	for _, season := range seasons {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !pos.includesSeason(season, now) {
			continue
		}
		episodes, err := m.deps.Catalog.Children(ctx, season.Key)
		if err != nil {
			return nil, err
		}
		sort.Slice(episodes, func(i, j int) bool { return episodes[i].Episode < episodes[j].Episode })
		var page []core.Title
		for _, ep := range episodes {
			if pos.includesEpisode(ep, show.Key, now) {
				ep.ShowKey = show.Key
				ep.ShowTitle = show.Title
				page = append(page, ep)
			}
		}
		for start := 0; start < len(page); start += pageSize {
			batch := page[start:min(start+pageSize, len(page))]
			if !canFilter {
				return &batch[0], nil
			}
			keys := make([]core.RatingKey, len(batch))
			for i, ep := range batch {
				keys[i] = ep.Key
			}
			statuses, err := state.GetMany(ctx, userID, keys)
			if err != nil {
				return nil, err
			}
			for _, ep := range batch {
				if ep.Key == pos.key && pos.resume || statuses[ep.Key].ViewCount == 0 {
					return &ep, nil
				}
			}
		}
	}
	return nil, ctx.Err()
}

func (m *Manager) finishIntent(ctx context.Context, intent WarmIntent) {
	if m.deps.WatchlistDone != nil {
		_ = m.deps.WatchlistDone(ctx, intent)
	}
}
func (m *Manager) enabled(c config.Cache) bool {
	m.mu.Lock()
	pending := m.intentPass
	m.mu.Unlock()
	return enabled(c) || (pending && c.Mode != "off" && !c.DisableSpeculation)
}

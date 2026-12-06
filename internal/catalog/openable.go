package catalog

import (
	"context"

	"github.com/braedonsaunders/ether/internal/core"
)

// SetPlaybackPins installs the owner pin lookup used by release visibility.
func (c *Catalog) SetPlaybackPins(pins func(core.RatingKey) bool) {
	c.playbackPins.Store(&pins)
	c.InvalidatePlaybackPinVisibility()
}

// InvalidatePlaybackPinVisibility refreshes cached browse pages and totals.
func (c *Catalog) InvalidatePlaybackPinVisibility() { c.writeGen.Add(1) }

func (c *Catalog) HasPlaybackPin(key core.RatingKey) bool {
	pins := c.playbackPins.Load()
	return pins != nil && (*pins)(key)
}

// orPlaybackPin wraps a release-only predicate. Access and library rules
// must remain outside it.
func (c *Catalog) orPlaybackPin(alias, predicate string) string {
	if c.playbackPins.Load() == nil {
		return predicate
	}
	direct := "EXISTS (SELECT 1 FROM resolver_pins rp WHERE rp.rating_key=" + alias + ".key)"
	children := "EXISTS (SELECT 1 FROM catalog_titles ep JOIN resolver_pins rp ON rp.rating_key=ep.key WHERE ep.type='episode' AND ep.adult=0 AND ((ep.show_key=" + alias + ".key AND " + alias + ".type='show') OR (ep.show_key=" + alias + ".show_key AND ep.season=" + alias + ".season AND " + alias + ".type='season')))"
	return "(" + predicate + " OR " + direct + " OR (" + alias + ".type IN ('show','season') AND " + children + "))"
}

// hasPinnedChild keeps a pinned episode reachable through its show and season.
func (c *Catalog) hasPinnedChild(ctx context.Context, t *core.Title) bool {
	if c.playbackPins.Load() == nil || t.Adult {
		return false
	}
	query := `SELECT EXISTS (SELECT 1 FROM catalog_titles ep JOIN resolver_pins rp ON rp.rating_key=ep.key WHERE ep.type='episode' AND ep.adult=0 AND ep.show_key=?`
	args := []any{int64(t.Key)}
	switch t.Type {
	case core.TypeSeason:
		query += " AND ep.season=?"
		args = []any{int64(t.ShowKey), t.Season}
	case core.TypeShow:
	default:
		return false
	}
	var found bool
	return c.db.QueryRowContext(ctx, query+")", args...).Scan(&found) == nil && found
}

// TitleOpenable is the admission predicate over loaded catalogue facts.
func (c *Catalog) TitleOpenable(t *core.Title) bool {
	if t == nil {
		return false
	}
	// Virtual episode-order containers are owned by the episode-order adapter.
	if t.Type != core.TypeMovie && t.Type != core.TypeShow {
		return !t.Adult && (!t.IsFutureRelease(c.now()) || c.HasPlaybackPin(t.Key))
	}
	return c.visibleTitle(t) && (!t.IsFutureRelease(c.now()) || c.HasPlaybackPin(t.Key))
}

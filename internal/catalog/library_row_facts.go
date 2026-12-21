package catalog

import (
	"context"
	"slices"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
)

type libraryRowFactsKey struct{}
type libraryRowFacts map[*core.Title]time.Time

// DeferLibraryRowFacts batches the full metadata for SQL-gated movie and
// series windows. The caller supplies the completed browse windows before
// ranking them. Their individual membership, order and added dates come
// from Browse, and remain attached to each window.
func (c *Catalog) DeferLibraryRowFacts(ctx context.Context) (context.Context, func([][]core.Title) error) {
	// The recency caller already postpones series counts. That also keeps
	// its unfinished windows out of the shared browse cache.
	if ctx.Value(searchShowCountsKey{}) == nil {
		return ctx, nil
	}
	pending := make(libraryRowFacts)
	gen, minute := c.WriteGeneration(), c.minuteBucket()
	return context.WithValue(ctx, libraryRowFactsKey{}, pending), func(pages [][]core.Title) error {
		var titles []core.Title
		for _, page := range pages {
			if _, ok := pending.addedTime(page); ok {
				titles = append(titles, page...)
			}
		}
		if len(titles) == 0 {
			return nil
		}
		if gen != c.WriteGeneration() || minute != c.minuteBucket() {
			return core.ErrNotAvailable
		}
		// Hydrate copies so a failed batch leaves the caller free to retry
		// the original browses. The normal hydrator deduplicates the keys.
		full, err := c.hydrateTitleRows(ctx, titles, gen, minute, true, false)
		if err != nil {
			return err
		}
		if err := c.ProjectEpisodeTitles(ctx, full); err != nil {
			return err
		}
		remaining := full
		for _, page := range pages {
			asOf, ok := pending.addedTime(page)
			if !ok {
				continue
			}
			if asOf.IsZero() {
				return core.ErrNotAvailable
			}
			if err := c.applyAirAddedTimes(ctx, remaining[:len(page)], asOf); err != nil {
				return err
			}
			remaining = remaining[len(page):]
		}
		if gen != c.WriteGeneration() || minute != c.minuteBucket() {
			return core.ErrNotAvailable
		}
		for _, page := range pages {
			if _, ok := pending.addedTime(page); ok {
				for i := range page {
					page[i] = cloneTitle(full[i])
				}
				full = full[len(page):]
			}
		}
		return nil
	}
}

func deferLibraryRowFacts(ctx context.Context, titles []core.Title) bool {
	pending, _ := ctx.Value(libraryRowFactsKey{}).(libraryRowFacts)
	if pending == nil || len(titles) == 0 || slices.ContainsFunc(titles, func(title core.Title) bool {
		return title.Type != core.TypeMovie && title.Type != core.TypeShow
	}) {
		return false
	}
	pending[&titles[0]] = time.Time{}
	return true
}

func deferredLibraryRowFacts(ctx context.Context, titles []core.Title) bool {
	pending, _ := ctx.Value(libraryRowFactsKey{}).(libraryRowFacts)
	_, ok := pending.addedTime(titles)
	return ok
}

func (pending libraryRowFacts) addedTime(titles []core.Title) (time.Time, bool) {
	if len(titles) == 0 {
		return time.Time{}, false
	}
	now, ok := pending[&titles[0]]
	return now, ok
}

func (c *Catalog) applyBrowseAddedTimes(ctx context.Context, titles []core.Title, now time.Time) error {
	pending, _ := ctx.Value(libraryRowFactsKey{}).(libraryRowFacts)
	if _, ok := pending.addedTime(titles); ok {
		pending[&titles[0]] = now
		return nil
	}
	return c.applyAirAddedTimes(ctx, titles, now)
}

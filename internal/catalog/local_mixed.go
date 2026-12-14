package catalog

import (
	"context"

	"github.com/braedonsaunders/ether/internal/core"
)

// AllowsLocalTitleRanks reports whether catalogue rules can use the complete
// admitted local membership ordered by the persisted title key.
func (c *Catalog) AllowsLocalTitleRanks(f core.Filter, viewer int64) bool {
	return localLibrarySource(f) != "" &&
		c.libraryViewerPolicy(f, viewer, false).Passive() &&
		c.libraryViewerPolicy(f, viewer, true).Passive()
}

// CachedAdmittedLocalTitles hydrates catalogue keys already selected by local
// membership and policy. A matched file supplies release admission; cached
// titles still go through the adult and season checks.
func (c *Catalog) CachedAdmittedLocalTitles(ctx context.Context, keys []core.RatingKey) (map[core.RatingKey]core.Title, error) {
	return c.cachedProjectedTitles(ctx, keys, c.visibleLocalTitle)
}

// LocalLibraryTitles checks local membership and browse policy for a set of
// keys, then hydrates the admitted keys from title snapshots.
func (c *Catalog) LocalLibraryTitles(ctx context.Context, f core.Filter, keys []core.RatingKey) (map[core.RatingKey]core.Title, error) {
	if len(keys) == 0 || localLibrarySource(f) == "" {
		return map[core.RatingKey]core.Title{}, nil
	}
	f.IncludeKeys = keys
	matched, err := c.matchTitleKeys(ctx, c.metadataReader(ctx), f)
	if err != nil {
		return nil, err
	}
	admitted := make([]core.RatingKey, 0, len(matched))
	for key := range matched {
		admitted = append(admitted, key)
	}
	return c.CachedAdmittedLocalTitles(ctx, admitted)
}

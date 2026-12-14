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

// LocalLibraryTitles hydrates known keys in a local library. The stored
// membership is the availability gate for these keys.
func (c *Catalog) LocalLibraryTitles(ctx context.Context, f core.Filter, keys []core.RatingKey) (map[core.RatingKey]core.Title, error) {
	out := make(map[core.RatingKey]core.Title, len(keys))
	if len(keys) == 0 || localLibrarySource(f) == "" {
		return out, nil
	}
	f = c.viewerPaging(ctx, f)
	f.IncludeKeys = keys
	where, args, err := c.browseWhere(f)
	if err != nil {
		return nil, err
	}
	titles, err := c.queryPagedTitles(ctx, `SELECT `+prefixedCols("t")+` FROM catalog_titles t WHERE `+where, args...)
	if err != nil {
		return nil, err
	}
	for _, title := range titles {
		out[title.Key] = title
	}
	return out, nil
}

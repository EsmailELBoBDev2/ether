package catalog

import (
	"context"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
	"github.com/braedonsaunders/ether/internal/viewerpolicy"
)

func (c *Catalog) cacheableLabelledGenres(f core.Filter) bool {
	return store.DialectOf(c.db) == store.SQLite &&
		(f.Type == core.TypeMovie || f.Type == core.TypeShow) &&
		c.hasLiveCollectionLabels(f) && !filterHasViewerState(f) &&
		len(f.CatalogueSources) == 0 && f.CollectionMembers == 0 &&
		!directBrowseEvidence(f) && !otherBrowseEvidence(f)
}

// A share label can change when an owner edits a tag or collection outside
// the catalogue writer. Only reuse the exact filter under its durable policy
// revision. The ordinary facet cache can serve stale counts during a recount,
// which would make a revoked genre visible here.
func (c *Catalog) labelledGenres(ctx context.Context, f core.Filter) ([]core.FacetValue, error) {
	db := c.metadataReader(ctx)
	epoch, err := viewerpolicy.Read(ctx, db)
	if err != nil || epoch <= 0 {
		return c.countFacet(ctx, f, "genre")
	}
	key := "labelled-genre|" + c.browseAvailabilityPolicyKey(f) + "|" + browseFilterKey(f)
	gen, minute := c.writeGen.Load(), c.minuteBucket()
	c.cacheMu.RLock()
	entry, ok := c.facetCache[key]
	c.cacheMu.RUnlock()
	if ok && entry.gen == gen && entry.minute == minute && entry.labelEpoch == epoch {
		if current, err := viewerpolicy.Read(ctx, db); err == nil && current == epoch && c.writeGen.Load() == gen {
			return append([]core.FacetValue{}, entry.vals...), nil
		}
		return c.countFacet(ctx, f, "genre")
	}

	vals, err := c.countFacet(ctx, f, "genre")
	if err != nil {
		return nil, err
	}
	if current, err := viewerpolicy.Read(ctx, db); err == nil && current == epoch && c.writeGen.Load() == gen {
		entry := cachedFacet{vals: append([]core.FacetValue{}, vals...), gen: gen, minute: minute, labelEpoch: epoch}
		c.cacheMu.Lock()
		if _, exists := c.facetCache[key]; !exists && len(c.facetCache) >= 512 {
			c.facetCache = map[string]cachedFacet{}
		}
		c.facetCache[key] = entry
		c.cacheMu.Unlock()
	}
	return vals, nil
}

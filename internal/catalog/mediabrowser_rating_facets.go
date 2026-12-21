package catalog

import (
	"cmp"
	"context"
	"slices"
	"strings"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/sharefilter"
	"github.com/braedonsaunders/ether/internal/store"
)

const ratingFacetIndex = "catalog_titles_type_browse_content_rating"

// MediaBrowserFacetFilter reads movie rating facets for live label shares on
// SQLite. The grouped count can stream the rating index, and a tag used on any
// item is read once instead of being looked up for every candidate movie.
func (c *Catalog) MediaBrowserFacetFilter(ctx context.Context, f core.Filter, facet string) ([]core.FacetValue, error) {
	if facet != "contentRating" || store.DialectOf(c.db) != store.SQLite || f.Type != core.TypeMovie ||
		len(f.IncludeCollectionNames) != 1 || core.IndexedFacetReads(ctx) || f.IncludeKeys != nil ||
		c.browseIndexHint(f) != "" {
		return c.FacetFilter(ctx, f, facet)
	}
	label := strings.ToLower(strings.TrimSpace(f.IncludeCollectionNames[0]))
	if label == "" {
		return c.FacetFilter(ctx, f, facet)
	}
	filter := c.viewerPaging(ctx, f)
	read := func(ctx context.Context) ([]core.FacetValue, error) {
		return c.readLabelledMovieRatings(ctx, filter, label)
	}
	if store.CatalogueRead(ctx) {
		return read(ctx)
	}
	key := browseCountRead{c.facetCacheKey(filter, facet), c.writeGen.Load(), c.minuteBucket()}
	values, err := c.facetReads.Do(ctx, key, read)
	return slices.Clone(values), err
}

func (c *Catalog) readLabelledMovieRatings(ctx context.Context, f core.Filter, label string) ([]core.FacetValue, error) {
	filter := f
	filter.IncludeCollectionNames = nil
	conds, args, err := c.browseConditions(ctx, filter, false, browseAllTiers, c.config(), c.now().Unix(), false, false, nil)
	if err != nil {
		return nil, err
	}
	if !slices.Contains(conds, browsableTitlePredicate) || !slices.Contains(conds, "t.adult=0") {
		// This call is already inside the facet read for this key.
		return c.countFacet(ctx, f, "contentRating")
	}

	memberKey := ""
	if c.ownerCollectionLabels {
		memberKey = "CASE WHEN t.show_key<>0 THEN t.show_key ELSE t.key END"
	}
	// Suppress the blank-name branch in the shared predicate. A tag on any
	// key, even outside this library, disables that branch for an allow label.
	nameOrMember, grantArgs := sharefilter.CollectionLabelPredicateSQL(store.SQLite,
		"NULLIF(TRIM(t.collection_name),'')", memberKey, []string{label}, false)
	query := `WITH rating_label_tags AS MATERIALIZED (
		SELECT key FROM catalog_owner_tags WHERE tag=?
	)
	SELECT t.content_rating, COUNT(*), MIN(t.content_rating_rank)
	FROM catalog_titles t` + c.indexedBy(ratingFacetIndex) + ` WHERE t.content_rating<>'' AND
		(t.key IN rating_label_tags OR t.show_key IN rating_label_tags
		OR (TRIM(t.collection_name)='' AND NOT EXISTS (SELECT 1 FROM rating_label_tags))
		OR ` + nameOrMember + `) AND (` + strings.Join(conds, " AND ") + `)
	GROUP BY t.content_rating`
	bind := append([]any{label}, grantArgs...)
	rows, err := store.QueryRead(ctx, c.metadataReader(ctx), query, append(bind, args...)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	type rankedRating struct {
		value core.FacetValue
		rank  int
	}
	var ratings []rankedRating
	for rows.Next() {
		var r rankedRating
		if err := rows.Scan(&r.value.Key, &r.value.Count, &r.rank); err != nil {
			return nil, err
		}
		r.value.Title = r.value.Key
		ratings = append(ratings, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// Sort the grouped values in the same order as the generic count.
	slices.SortFunc(ratings, func(a, b rankedRating) int {
		if n := cmp.Compare(a.rank, b.rank); n != 0 {
			return n
		}
		return strings.Compare(a.value.Key, b.value.Key)
	})
	out := make([]core.FacetValue, 0, len(ratings))
	for _, r := range ratings {
		out = append(out, r.value)
	}
	return out, nil
}

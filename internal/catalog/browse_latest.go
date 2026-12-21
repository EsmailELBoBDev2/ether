package catalog

import (
	"context"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/sharefilter"
	"github.com/braedonsaunders/ether/internal/store"
)

func (c *Catalog) usePostgresScopedMovieLatest(ctx context.Context, q core.BrowseQuery) bool {
	f := q.Filter
	return core.ScopedEmbyLatest(ctx) && store.DialectOf(c.db) == store.Postgres &&
		f.Type == core.TypeMovie && f.KnownAddedDate && len(f.IncludeCollectionNames) > 0 &&
		f.IncludeKeys == nil && f.CollectionMembers == 0 && len(f.CatalogueSources) == 0 && !f.LocalOnly && !f.LocalFileAdded &&
		q.NoTotal && !q.CheapTotal && q.Sort == core.SortAdded && q.Desc &&
		q.AfterKey == 0 && !q.SortLastViewed && len(q.SecondarySorts) == 0 && len(q.SortTerms) == 0
}

// The restricted date walk can reject most movies. Resolve owner tags and
// shared collection grants once per statement, then hydrate only the page's
// keys. The page still applies the ordinary catalogue and watch predicates
// before limiting, and reads the grants live.
func (c *Catalog) postgresScopedMovieLatest(labels []string, where string, args []any) (string, []any) {
	allow := sharefilter.PostgresBrowseLabelSQL(labels, false, c.ownerCollectionLabels)
	query := `WITH ` + allow.CTEs + `, page AS (
		SELECT t.key, t.released_ts FROM catalog_titles t` + allow.Joins + `
		WHERE ` + where + ` AND ` + allow.Predicate + `
		ORDER BY t.released_ts DESC, t.key ASC LIMIT ? OFFSET ?
	)
	SELECT ` + prefixedCols("t") + ` FROM page p
	CROSS JOIN LATERAL (SELECT * FROM catalog_titles WHERE key=p.key OFFSET 0) t
	ORDER BY p.released_ts DESC, p.key ASC`
	bind := append(allow.CTEArgs, args...)
	return query, append(bind, allow.PredicateArgs...)
}

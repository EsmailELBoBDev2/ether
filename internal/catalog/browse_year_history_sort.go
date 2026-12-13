package catalog

import (
	"context"

	"github.com/braedonsaunders/ether/internal/core"
)

func yearHistoryOrder(q core.BrowseQuery) bool {
	return (q.Filter.Type == core.TypeMovie || q.Filter.Type == core.TypeShow) && len(q.SortTerms) == 3 &&
		q.SortTerms[0] == (core.BrowseSortTerm{Sort: core.SortYear, Desc: true}) &&
		q.SortTerms[1] == (core.BrowseSortTerm{Sort: core.SortLastViewed, Desc: true, MissingLast: true}) &&
		q.SortTerms[2] == (core.BrowseSortTerm{Sort: core.SortTitle})
}

func (c *Catalog) browseYearHistoryPage(ctx context.Context, q core.BrowseQuery, where string, args []any, offset, limit int) ([]core.Title, error) {
	return c.readBrowseSortTerms(ctx, q, "t", "catalog_titles t"+c.browseIndexHint(q.Filter), where, args, offset, limit)
}

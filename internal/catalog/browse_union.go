package catalog

import (
	"context"
	"strings"

	"github.com/braedonsaunders/ether/internal/core"
)

// BrowseTitleUnion pages movie and series rows that match any of the library
// filters. Each filter carries its own source, rules and viewer policy. Using
// those as predicates on catalog_titles (key is its primary key) means both
// COUNT and LIMIT see each title exactly once, even when libraries overlap.
func (c *Catalog) BrowseTitleUnion(ctx context.Context, q core.BrowseQuery, filters []core.Filter) (core.Page, error) {
	page := core.Page{Items: []core.Title{}, TotalExact: true}
	if len(filters) == 0 {
		return page, nil
	}
	cfg, now := c.config(), c.now()
	predicates := make([]string, 0, len(filters))
	var args []any
	for _, f := range filters {
		if err := c.ensureCatalogueSources(ctx, f); err != nil {
			return core.Page{}, err
		}
		f = c.viewerPaging(ctx, f)
		where, values, err := c.browseWhereTier(f, false, browseAllTiers, cfg, now.Unix())
		if err != nil {
			return core.Page{}, err
		}
		predicates = append(predicates, "("+where+")")
		args = append(args, values...)
	}

	const from = " FROM catalog_titles t"
	where := " WHERE (" + strings.Join(predicates, " OR ") + ")"
	if !q.NoTotal {
		if err := c.db.QueryRowContext(ctx, "SELECT COUNT(*)"+from+where, args...).Scan(&page.Total); err != nil {
			return core.Page{}, err
		}
		if q.Offset >= page.Total {
			return page, nil
		}
	}

	var items []core.Title
	var err error
	switch {
	case q.SortLastViewed:
		// The watch row is unique per viewer and key, so this join preserves
		// the same cardinality as the count above.
		dir := " ASC"
		if q.Desc {
			dir = " DESC"
		}
		join := " LEFT JOIN state_watch w ON w.rating_key=t.key AND w.user_id=? AND w.last_viewed_at>0"
		order := "w.last_viewed_at" + dir + " NULLS LAST, t.sort_title ASC, t.key ASC"
		values := append([]any{q.SortViewerID}, args...)
		items, err = c.queryHistoryTitles(ctx, true, "SELECT "+prefixedCols("t")+", COALESCE(w.last_viewed_at,0)"+from+join+where+" ORDER BY "+order+" LIMIT ? OFFSET ?", append(values, q.Limit, q.Offset)...)
	default:
		order := browseOrder(q)
		switch q.Sort {
		case core.SortAdded, core.SortYear, core.SortRating, core.SortPopularity, core.SortDuration:
			col := browseSortColumn("t", q.Filter.Type, q.Sort)
			order = "CASE WHEN " + col + "=0 THEN 1 ELSE 0 END, " + order
		case core.SortIndex:
			// Root catalogue titles have no parent or item index.
			q.Sort = core.SortTitle
			order = browseOrder(q)
		}
		items, err = c.queryPagedTitles(ctx, "SELECT "+prefixedCols("t")+from+where+" ORDER BY "+order+browseKeyOrder("t", q)+" LIMIT ? OFFSET ?", append(args, q.Limit, q.Offset)...)
	}
	if err != nil {
		return core.Page{}, err
	}
	if q.Sort == core.SortAdded {
		if err := c.applyAirAddedTimes(ctx, items, now); err != nil {
			return core.Page{}, err
		}
	}
	if items != nil {
		page.Items = items
	}
	if q.NoTotal {
		page.Total, page.TotalExact = q.Offset+len(items), false
	}
	return page, nil
}

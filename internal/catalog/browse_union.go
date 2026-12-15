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
	c.ensureBrowseCredits(ctx, filters[0]) // Credits are common to every library filter.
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
	if err := c.db.QueryRowContext(ctx, "SELECT COUNT(*)"+from+where, args...).Scan(&page.Total); err != nil {
		return core.Page{}, err
	}
	if q.Offset >= page.Total {
		return page, nil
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
		ties := ", t.sort_title ASC, t.key ASC"
		values := append([]any{q.SortViewerID}, args...)
		keys := "SELECT t.key AS page_key, w.last_viewed_at AS viewed_at" + from + join + where +
			" ORDER BY w.last_viewed_at" + dir + " NULLS LAST" + ties + " LIMIT ? OFFSET ?"
		items, err = c.queryHistoryTitles(ctx, true, "SELECT "+prefixedCols("t")+", COALESCE(p.viewed_at,0)"+from+
			" JOIN ("+keys+") p ON t.key=p.page_key ORDER BY p.viewed_at"+dir+" NULLS LAST"+ties, append(values, q.Limit, q.Offset)...)
	case q.Sort == core.SortAdded:
		dir := " ASC"
		if q.Desc {
			dir = " DESC"
		}
		keys := "SELECT t.key AS page_key, " + c.airAddedProjection() + " AS page_added" + from + where +
			" ORDER BY page_added" + dir + " NULLS LAST, t.key ASC LIMIT ? OFFSET ?"
		values := append(airAddedArgs(now), args...)
		items, err = c.queryPagedTitles(ctx, "SELECT "+prefixedCols("t")+from+" JOIN ("+keys+
			") p ON t.key=p.page_key ORDER BY p.page_added"+dir+" NULLS LAST, t.key ASC", append(values, q.Limit, q.Offset)...)
	default:
		switch q.Sort {
		case core.SortIndex:
			// Root catalogue titles have no parent or item index.
			q.Sort = core.SortTitle
		case core.SortEpisodeSequence:
			q.Sort, q.Desc = core.SortKey, false
		}
		order := browseOrder(q) + browseKeyOrder("t", q)
		switch q.Sort {
		case core.SortYear, core.SortRating, core.SortPopularity, core.SortDuration:
			col := browseSortColumn("t", q.Filter.Type, q.Sort)
			order = "CASE WHEN " + col + "=0 THEN 1 ELSE 0 END, " + order
		}
		keys := "SELECT t.key AS page_key" + from + where + " ORDER BY " + order + " LIMIT ? OFFSET ?"
		items, err = c.queryPagedTitles(ctx, "SELECT "+prefixedCols("t")+from+" JOIN ("+keys+
			") p ON t.key=p.page_key ORDER BY "+order, append(args, q.Limit, q.Offset)...)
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
	c.kickBrowseMovieYears(ctx, items)
	return page, nil
}

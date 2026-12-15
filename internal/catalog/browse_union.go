package catalog

import (
	"context"
	"strings"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/frontend/kit/responseexpiry"
	"github.com/braedonsaunders/ether/internal/store"
)

// BrowseTitleUnion pages movie and series rows that match any of the library
// filters. Each filter carries its own source, rules and viewer policy. Using
// those as predicates on catalog_titles (key is its primary key) means both
// COUNT and LIMIT see each title exactly once, even when libraries overlap.
func (c *Catalog) BrowseTitleUnion(ctx context.Context, q core.BrowseQuery, filters []core.Filter, pluginRanks ...core.TitleBrowseRank) (core.Page, error) {
	return c.browseTitleUnion(ctx, q, filters, pluginRanks, false)
}

// BrowseCachedTitleUnion shares compact rank windows across adjacent pages
// and uses the same count for every sort of the same admitted title set.
func (c *Catalog) BrowseCachedTitleUnion(ctx context.Context, q core.BrowseQuery, filters []core.Filter, pluginRanks ...core.TitleBrowseRank) (core.Page, error) {
	return c.browseTitleUnion(ctx, q, filters, pluginRanks, !q.DirectTitleUnion)
}

func (c *Catalog) browseTitleUnion(ctx context.Context, q core.BrowseQuery, filters []core.Filter, pluginRanks []core.TitleBrowseRank, cache bool) (core.Page, error) {
	page := core.Page{Items: []core.Title{}, TotalExact: true}
	if len(filters) > 0 {
		c.ensureBrowseCredits(ctx, filters[0]) // Credits are common to every library filter.
	} else if len(pluginRanks) == 0 {
		responseexpiry.ReportScope(ctx)
		return page, nil
	}
	cfg, now := c.config(), c.now()
	predicates := make([]string, 0, len(filters))
	var args []any
	filterKeys := make([]string, 0, len(filters))
	for _, f := range filters {
		if err := c.ensureCatalogueSources(ctx, f); err != nil {
			return core.Page{}, err
		}
		f = c.viewerPaging(ctx, f)
		if cache {
			filterKeys = append(filterKeys, c.titleUnionFilterKey(f, now.Unix()))
		}
		where, values, err := c.browseWhereTier(f, false, browseAllTiers, cfg, now.Unix())
		if err != nil {
			return core.Page{}, err
		}
		predicates = append(predicates, "("+where+")")
		args = append(args, values...)
	}

	const from = " FROM catalog_titles t"
	where := " WHERE (" + strings.Join(predicates, " OR ") + ")"
	if cache || q.DirectTitleUnion || len(pluginRanks) > 0 {
		var catalogueRank core.TitleBrowseRank
		if len(predicates) > 0 {
			catalogueRank = c.catalogueTitleRank(q, from+where, args)
		}
		plan := newTitleUnionPlan(catalogueRank, pluginRanks)
		if cache {
			clock, err := c.titleUnionClock(ctx, filters, cfg, now, q.Sort, catalogueRank)
			if err != nil {
				return core.Page{}, err
			}
			plan.clock = clock
			if stamp, ok := c.titleUnionRevision(ctx, plan); ok {
				return c.cachedTitleUnionPage(ctx, q, plan, filterKeys, pluginRanks, stamp)
			}
		}
		if q.DirectTitleUnion || len(pluginRanks) > 0 {
			return c.readTitleUnionPage(ctx, q, plan)
		}
	}
	if err := c.db.QueryRowContext(ctx, "SELECT COUNT(*)"+from+where, args...).Scan(&page.Total); err != nil {
		return core.Page{}, err
	}
	if q.Limit <= 0 || q.Offset >= page.Total {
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

// catalogueTitleRank projects the same sort values as the standalone page.
// Only the selected keys are hydrated after the combined OFFSET/LIMIT.
func (c *Catalog) catalogueTitleRank(q core.BrowseQuery, scope string, args []any) core.TitleBrowseRank {
	value := browseSortColumn("t", "", q.Sort)
	membershipArgs := args
	switch q.Sort {
	case core.SortAdded:
		value = c.airAddedProjection()
		args = append(airAddedArgs(c.now()), args...)
	case core.SortPlayed, core.SortLastViewed:
		value = "(SELECT w.last_viewed_at FROM state_watch w WHERE w.user_id=? AND w.rating_key=t.key AND w.last_viewed_at>0)"
		args = append([]any{q.SortViewerID}, args...)
	case core.SortReleased, core.SortYear, core.SortRating, core.SortPopularity, core.SortDuration:
		value = "NULLIF(" + value + ",0)"
	case core.SortIndex:
		value = core.TitleIndexOrderSQL(store.DialectOf(c.db) == store.Postgres, "''", "0", "1", "0", "t.sort_title")
	case core.SortEpisodeSequence:
		value = "t.key"
	}
	return core.TitleBrowseRank{
		SQL:            "SELECT t.key AS rating_key, " + value + " AS sort_value, t.sort_title" + scope,
		Args:           args,
		MembershipSQL:  "SELECT t.key AS rating_key" + scope,
		MembershipArgs: membershipArgs,
	}
}

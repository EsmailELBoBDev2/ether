package catalog

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"github.com/braedonsaunders/ether/internal/core"
)

type titleUnionPlan struct {
	sources     []core.TitleBrowseRank
	hasPlugins  bool
	overlap     bool
	collections []int64
}

func newTitleUnionPlan(catalogue core.TitleBrowseRank, plugins []core.TitleBrowseRank) titleUnionPlan {
	p := titleUnionPlan{sources: make([]core.TitleBrowseRank, 0, len(plugins)+1), hasPlugins: len(plugins) > 0}
	if catalogue.SQL != "" {
		p.sources = append(p.sources, catalogue)
	}
	p.sources = append(p.sources, plugins...)
	owners := make(map[core.LibraryID]bool, len(plugins))
	collections := make(map[int64]bool)
	for _, rank := range plugins {
		p.overlap = p.overlap || owners[rank.PluginLibrary]
		owners[rank.PluginLibrary] = true
		if rank.CollectionID != 0 && !collections[rank.CollectionID] {
			collections[rank.CollectionID] = true
			p.collections = append(p.collections, rank.CollectionID)
		}
	}
	return p
}

func (c *Catalog) countTitleUnion(ctx context.Context, plan titleUnionPlan) (int, error) {
	parts := make([]string, 0, len(plan.sources))
	var args []any
	for _, rank := range plan.sources {
		if rank.MembershipSQL == "" {
			parts = append(parts, rank.SQL)
			args = append(args, rank.Args...)
		} else {
			parts = append(parts, rank.MembershipSQL)
			args = append(args, rank.MembershipArgs...)
		}
	}
	count := "COUNT(*)"
	if plan.overlap {
		count = "COUNT(DISTINCT rating_key)"
	}
	var total int
	err := c.db.QueryRowContext(ctx, "SELECT "+count+" FROM ("+strings.Join(parts, " UNION ALL ")+") counted", args...).Scan(&total)
	return total, err
}

type titleUnionRow struct {
	key    core.RatingKey
	viewed int64
}

func (c *Catalog) rankTitleUnion(ctx context.Context, plan titleUnionPlan, q core.BrowseQuery, total int) ([]titleUnionRow, error) {
	direction, ties := " ASC", ", rating_key ASC"
	if q.Desc && q.Sort != core.SortEpisodeSequence {
		direction = " DESC"
	}
	if q.Sort == core.SortReleased && !q.Desc {
		ties = ", rating_key DESC"
	}
	viewed := "0"
	if q.SortLastViewed {
		viewed = "sort_value"
		ties = ", sort_title ASC" + ties
	}
	order := " ORDER BY sort_value" + direction + " NULLS LAST" + ties
	prefix := q.Offset + min(q.Limit, total-q.Offset)
	parts := make([]string, 0, len(plan.sources))
	var args []any
	for _, rank := range plan.sources {
		args = append(args, rank.Args...)
		if !q.DirectTitleUnion && !plan.overlap && len(plan.sources) > 1 {
			// Disjoint sources can stop once their prefix is long enough
			// to supply the requested global page.
			parts = append(parts, "SELECT * FROM ("+rank.SQL+order+" LIMIT ?) source_page")
			args = append(args, prefix)
		} else {
			parts = append(parts, rank.SQL)
		}
	}
	ranks := strings.Join(parts, " UNION ALL ")
	from := " FROM (" + ranks + ") ranked"
	if plan.overlap {
		// A plugin title and its collection entries share the same key.
		from = " FROM (SELECT rating_key, MIN(sort_value) AS sort_value, MIN(sort_title) AS sort_title FROM (" +
			ranks + ") candidates GROUP BY rating_key) ranked"
	}
	rows, err := c.db.QueryContext(ctx, "SELECT rating_key, "+viewed+from+order+
		" LIMIT ? OFFSET ?", append(args, q.Limit, q.Offset)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]titleUnionRow, 0, min(q.Limit, total-q.Offset))
	for rows.Next() {
		var key core.RatingKey
		var lastViewed sql.NullInt64
		if err := rows.Scan(&key, &lastViewed); err != nil {
			return nil, err
		}
		out = append(out, titleUnionRow{key: key, viewed: lastViewed.Int64})
	}
	return out, rows.Err()
}

func (c *Catalog) readTitleUnionPage(ctx context.Context, q core.BrowseQuery, plan titleUnionPlan) (core.Page, error) {
	for range 2 {
		total, err := c.countTitleUnion(ctx, plan)
		if err != nil {
			return core.Page{}, err
		}
		if q.Limit <= 0 || q.Offset >= total {
			return core.Page{Items: []core.Title{}, Total: total, TotalExact: true}, nil
		}
		rows, err := c.rankTitleUnion(ctx, plan, q, total)
		if err != nil {
			return core.Page{}, err
		}
		page, err := c.hydrateTitleUnionPage(ctx, q, total, rows)
		if err != nil || len(page.Items) == min(q.Limit, total-q.Offset) {
			return page, err
		}
		// A concurrent change or an incomplete source prefix can invalidate
		// the earlier count. Recount and rank the requested offset directly.
		q.DirectTitleUnion = true
	}
	return core.Page{}, fmt.Errorf("catalog: incomplete title union page at offset %d", q.Offset)
}

func (c *Catalog) hydrateTitleUnionPage(ctx context.Context, q core.BrowseQuery, total int, rows []titleUnionRow) (core.Page, error) {
	var nativeKeys []core.RatingKey
	for _, row := range rows {
		if !row.key.IsPluginKey() {
			nativeKeys = append(nativeKeys, row.key)
		}
	}
	titles, err := c.titlesInKeyOrder(ctx, nativeKeys)
	if err != nil {
		return core.Page{}, err
	}
	if q.Sort == core.SortAdded {
		if err := c.applyAirAddedTimes(ctx, titles, c.now()); err != nil {
			return core.Page{}, err
		}
	}
	c.kickBrowseMovieYears(ctx, titles)
	native := make(map[core.RatingKey]core.Title, len(titles))
	for _, title := range titles {
		native[title.Key] = title
	}
	page := core.Page{Items: make([]core.Title, 0, len(rows)), Total: total, TotalExact: true}
	for _, row := range rows {
		title, ok := native[row.key]
		if !ok {
			if !row.key.IsPluginKey() {
				// A catalogue write can remove a ranked key before hydration.
				page.Total--
				continue
			}
			title = core.Title{Key: row.key}
		}
		title.LastViewedSortAt = row.viewed
		page.Items = append(page.Items, title)
	}
	return page, nil
}

package catalog

import (
	"context"
	"fmt"
	"math/rand/v2"
	"strings"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
)

// useIndexedSort lowers terms only when the existing path can honor each
// term, including its treatment of undated items and its tie order.
func useIndexedSort(q core.BrowseQuery) core.BrowseQuery {
	if len(q.SortTerms) != 1 {
		return q
	}
	first := q.SortTerms[0]

	dir, suffix := " ASC", "_asc"
	if first.Desc {
		dir, suffix = " DESC", "_desc"
	}
	if len(q.SortTerms) == 1 && alias == "e" && first.Scope == core.TypeShow && first.Sort == core.SortTitle {
		return indexedSortPage{"catalog_episode_show_title" + suffix, "e.episode_show_sort_title" + dir + ", e.key ASC"}
	}
	if first.Scope != "" {
		return indexedSortPage{}
	}
	childNumber := "episode"
	if alias == "s" {
		childNumber = "season"
	}
	if len(q.SortTerms) == 1 {
		switch {
		case alias != "t" && first.Sort == core.SortIndex:
			return indexedSortPage{"catalog_" + childNumber + "_number" + suffix, alias + "." + childNumber + dir + ", " + alias + ".key"}
		case alias == "s" && first.Sort == core.SortAdded:
			return indexedSortPage{"catalog_season_added" + suffix, "s.season_added_ts" + dir + ", s.key ASC"}
		case alias == "s" && first.Sort == core.SortReleased && first.MissingLast:
			keyDir := " DESC"
			if first.Desc {
				keyDir = " ASC"
			}
			return indexedSortPage{"catalog_season_premiere" + suffix, "(s.season_premiere_ts=0), s.season_premiere_ts" + dir + ", s.key" + keyDir}
		}
	}
	if len(q.SortTerms) == 2 && alias != "t" && first.Sort == core.SortTitle && !first.Desc {
		second := q.SortTerms[1]
		if second.Sort == core.SortIndex && second.Scope == "" && !second.Desc {
			return indexedSortPage{"catalog_" + childNumber + "_title_index", alias + ".sort_title, " + alias + "." + childNumber + ", " + alias + ".key"}
		}
	}
	return indexedSortPage{}
}

func (c *Catalog) readIndexedSortPage(ctx context.Context, alias, where string, args []any, sort indexedSortPage, offset, limit int) ([]core.Title, error) {
	query := "SELECT " + prefixedCols(alias) + " FROM " + c.sortPageFrom(alias, sort.index) +
		" WHERE " + where + " ORDER BY " + sort.order + " LIMIT ? OFFSET ?"
	return c.queryPagedTitles(ctx, query, append(append([]any{}, args...), limit, offset)...)
}

func (c *Catalog) browseSortTermPage(ctx context.Context, q core.BrowseQuery, alias, from, where string, args []any, offset, limit int) ([]core.Title, error) {
	first := q.SortTerms[0]
	if len(q.SortTerms) == 1 && first.Sort == core.SortRandom && first.Scope == "" {
		return c.browseShufflePage(ctx, q, alias, c.sortPageFrom(alias, shuffleIndex), where, args, offset, limit)
	}
	if sort := indexedBrowseSort(q, alias); sort.index != "" {
		return c.readIndexedSortPage(ctx, alias, where, args, sort, offset, limit)
	}
	if alias == "t" && yearHistoryOrder(q) {
		return c.browseYearHistoryPage(ctx, q, where, args, offset, limit)
	}
	// Arbitrary combinations (including terms from different parent rows or
	// viewer state) have no common index and a tie group may span the whole
	// library. Keep the requested order even when it requires a full sort.
	return c.readBrowseSortTerms(ctx, q, alias, from, where, args, offset, limit)
}

func (c *Catalog) readBrowseSortTerms(ctx context.Context, q core.BrowseQuery, alias, from, where string, args []any, offset, limit int) ([]core.Title, error) {
	sort := c.compileBrowseSort(ctx, q, alias, from)
	order := strings.Join(sort.order, ", ")
	page := "SELECT " + alias + ".key AS page_key, " + strings.Join(sort.values, ", ") + " FROM " + sort.from +
		" WHERE " + where + " ORDER BY " + order + " LIMIT ? OFFSET ?"
	cols := prefixedCols("result")
	if sort.history != "" {
		cols += ", COALESCE(p." + sort.history + ",0)"
	}
	query := "SELECT " + cols + " FROM (" + page + ") p JOIN catalog_titles result ON result.key=p.page_key ORDER BY " + order
	args = append(append([]any{}, args...), limit, offset)
	if sort.history != "" {
		return c.queryHistoryTitles(ctx, true, query, args...)
	}
	return c.queryPagedTitles(ctx, query, args...)
}

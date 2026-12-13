package catalog

import (
	"context"
	"fmt"
	"math/rand/v2"
	"strings"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
)

// useIndexedSort lowers terms only when the existing path can honor each
// term, including its treatment of undated items and its tie order.
func useIndexedSort(q core.BrowseQuery) core.BrowseQuery {
	if len(q.SortTerms) != 1 {
		return q
	}
	first := q.SortTerms[0]
	if first.Scope != "" || first.Sort == core.SortRandom || first.Sort == core.SortIndex ||
		(q.Filter.Type == core.TypeSeason && (first.Sort == core.SortAdded || first.Sort == core.SortReleased)) {
		return q
	}
	if first.Sort.IsLastViewed() {
		q.SortLastViewed, q.Desc = true, first.Desc
		if q.SortViewerID == 0 {
			q.SortViewerID = q.Filter.CatalogViewerID
		}
		if q.Filter.Type == core.TypeEpisode || q.Filter.Type == core.TypeSeason {
			q.Sort = ""
		} else {
			q.Sort = core.SortTitle
		}
	} else {
		q.Sort, q.Desc = first.Sort, first.Desc
		q.SortLastViewed = false
	}
	q.SecondarySorts = nil
	q.SortTerms = nil
	return q
}

type browseShuffle struct {
	seed int64
	at   time.Time
}

// A client which pages the same unseeded request keeps its first page's
// seed. The table is bounded and keyed by viewer, device and query.
func (c *Catalog) browseShuffleSeed(ctx context.Context, q core.BrowseQuery) int64 {
	seed := rand.Int64()
	scope := core.BrowseScope(ctx)
	if scope == "" {
		return seed
	}
	key := fmt.Sprintf("%d:%s", q.Filter.CatalogViewerID, scope)
	now := time.Now()
	c.cacheMu.Lock()
	defer c.cacheMu.Unlock()
	if previous, ok := c.browseShuffles[key]; ok && q.Offset > 0 && now.Sub(previous.at) < 30*time.Minute {
		seed = previous.seed
	}
	if len(c.browseShuffles) >= 1024 {
		var oldestKey string
		oldest := now
		for k, state := range c.browseShuffles {
			if !state.at.After(oldest) {
				oldestKey, oldest = k, state.at
			}
		}
		delete(c.browseShuffles, oldestKey)
	}
	if c.browseShuffles == nil {
		c.browseShuffles = make(map[string]browseShuffle)
	}
	c.browseShuffles[key] = browseShuffle{seed: seed, at: now}
	return seed
}

type browseSortSQL struct {
	from        string
	values      []string
	order       []string
	expressions []string
	history     string
}

func (c *Catalog) compileBrowseSort(ctx context.Context, q core.BrowseQuery, alias, from string) browseSortSQL {
	result := browseSortSQL{from: from}
	viewer := q.SortViewerID
	if viewer == 0 {
		viewer = q.Filter.CatalogViewerID
	}
	var seed int64
	var seeded, hasSeason bool
	now := c.now().Unix()
	for i, term := range q.SortTerms {
		target := alias
		typ := q.Filter.Type
		switch {
		case term.Scope == core.TypeShow && alias != "t":
			target, typ = "t", core.TypeShow
		case term.Scope == core.TypeSeason && alias == "e":
			target, typ = "sn", core.TypeSeason
			if !hasSeason {
				result.from += " LEFT JOIN catalog_titles sn ON sn.show_key=e.show_key AND sn.season=e.season AND sn.type='season'"
				hasSeason = true
			}
		}
		value := sortColumn(target, term.Sort)
		desc := term.Desc
		switch term.Sort {
		case core.SortLastViewed:
			value = fmt.Sprintf("(SELECT w.last_viewed_at FROM state_watch w WHERE w.user_id=%d AND w.rating_key=%s.key AND w.last_viewed_at>0)", viewer, target)
		case core.SortIndex:
			if typ == core.TypeSeason {
				value = target + ".season"
			} else if typ == core.TypeEpisode {
				value = target + ".episode"
			} else {
				value = target + ".key"
			}
		case core.SortRandom:
			randomSeed := term.Seed
			if !term.Seeded {
				if !seeded {
					seed, seeded = c.browseShuffleSeed(ctx, q), true
				}
				randomSeed = seed
			}
			rank := shuffleRank(target)
			pivot, reverse := shuffleStart(randomSeed, term.Desc)
			desc = reverse
			if desc {
				value = fmt.Sprintf("((%s)-%d+%d)%%%d", rank, pivot+1, shuffleRange, shuffleRange)
			} else {
				value = fmt.Sprintf("((%s)-%d+%d)%%%d", rank, pivot, shuffleRange, shuffleRange)
			}
		case core.SortReleased:
			if typ == core.TypeSeason {
				value = seasonDates(target, now).premiere
			}
		case core.SortAdded:
			switch typ {
			case core.TypeSeason:
				value = seasonDates(target, now).added
			case core.TypeShow:
				value = target + ".show_added_ts"
			default:
				value = fmt.Sprintf("CASE WHEN %[1]s.release_known=1 AND %[1]s.released_ts<=%[2]d THEN %[1]s.released_ts ELSE 0 END", target, now)
			}
		}
		if term.MissingLast && term.Sort != core.SortLastViewed {
			value = core.ReleaseDateSQL(value)
		}
		name := fmt.Sprintf("sort_%d", i)
		result.values = append(result.values, value+" AS "+name)
		if term.Sort.IsLastViewed() && result.history == "" {
			result.history = name
		}
		direction := " ASC NULLS LAST"
		if desc {
			direction = " DESC NULLS LAST"
		}
		// Both engines must agree about missing parents and dates.
		result.order = append(result.order, name+direction)
		result.expressions = append(result.expressions, value+direction)
	}
	tie := " ASC"
	first := q.SortTerms[0]
	if first.Sort == core.SortReleased && !first.Desc {
		tie = " DESC"
	}
	if len(q.SortTerms) == 1 {
		switch first.Sort {
		case core.SortRandom:
			if strings.Contains(result.order[0], " DESC ") {
				tie = " DESC"
			}
		case core.SortLastViewed:
			if alias == "t" {
				result.values = append(result.values, "t.sort_title AS history_title")
				result.order = append(result.order, "history_title ASC")
				result.expressions = append(result.expressions, "t.sort_title ASC")
			}
		}
	}
	result.order = append(result.order, "page_key"+tie)
	result.expressions = append(result.expressions, alias+".key"+tie)
	return result
}

// sortPageFrom keeps the sorted child as the outer loop and looks up its
// parent by key. Source and visibility predicates still apply to each row.
func (c *Catalog) sortPageFrom(alias, index string) string {
	hint := c.indexedBy(index)
	if index == "" && store.DialectOf(c.db) == store.SQLite {
		hint = " NOT INDEXED"
	}
	from := "catalog_titles " + alias + hint
	if alias != "t" {
		from += " CROSS JOIN catalog_titles t ON t.key=" + alias + ".show_key"
	}
	return from
}

type indexedSortPage struct {
	index string
	order string
}

func indexedBrowseSort(q core.BrowseQuery, alias string) indexedSortPage {
	first := q.SortTerms[0]
	if first.Scope != "" {
		return indexedSortPage{}
	}
	dir, suffix := " ASC", "_asc"
	if first.Desc {
		dir, suffix = " DESC", "_desc"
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

const browseSortCandidateLimit = 512

// Cross-table terms and arbitrary mixed directions can leave a tie group as
// large as the whole library. Preserve the exact order when the admitted
// keys fit the fixed window. For larger sets, use an indexed leading term
// where available, with a stable indexed title or key order otherwise.
func (c *Catalog) browseSortTermPage(ctx context.Context, q core.BrowseQuery, alias, from, where string, args []any, total, offset, limit int) ([]core.Title, error) {
	first := q.SortTerms[0]
	if len(q.SortTerms) == 1 && first.Sort == core.SortRandom && first.Scope == "" {
		return c.browseShufflePage(ctx, q, alias, c.sortPageFrom(alias, shuffleIndex), where, args, offset, limit)
	}
	if sort := indexedBrowseSort(q, alias); sort.index != "" {
		return c.readIndexedSortPage(ctx, alias, where, args, sort, offset, limit)
	}
	if total <= browseSortCandidateLimit {
		keys, err := c.browseSortKeys(ctx, alias, from, where, args)
		if err != nil {
			return nil, err
		}
		if len(keys) <= browseSortCandidateLimit {
			if len(keys) == 0 {
				return []core.Title{}, nil
			}
			predicate, keyArgs := c.keyMembership(alias+".key", false, keys)
			// Recheck admission in the page statement in case a writer
			// changed visibility after the candidate read.
			return c.readBrowseSortTerms(ctx, q, alias, c.sortPageFrom(alias, ""), predicate+" AND "+where,
				append(keyArgs, args...), offset, limit)
		}
	}

	single := q
	single.SortTerms = q.SortTerms[:1]
	if first.Scope == "" && first.Sort == core.SortRandom {
		return c.browseShufflePage(ctx, single, alias, c.sortPageFrom(alias, shuffleIndex), where, args, offset, limit)
	}
	if first.Scope == "" && first.Sort.IsLastViewed() {
		return c.browseHistoryPage(ctx, useIndexedSort(single), where, args, alias, offset, limit)
	}
	if sort := indexedBrowseSort(single, alias); sort.index != "" {
		return c.readIndexedSortPage(ctx, alias, where, args, sort, offset, limit)
	}
	return c.readIndexedSortPage(ctx, alias, where, args, fallbackBrowseSort(q, alias), offset, limit)
}

func (c *Catalog) browseSortKeys(ctx context.Context, alias, from, where string, args []any) ([]core.RatingKey, error) {
	rows, err := c.db.QueryContext(ctx, "SELECT "+alias+".key FROM "+from+" WHERE "+where+" LIMIT ?", append(append([]any{}, args...), browseSortCandidateLimit+1)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var keys []core.RatingKey
	for rows.Next() {
		var key core.RatingKey
		if err := rows.Scan(&key); err != nil {
			return nil, err
		}
		keys = append(keys, key)
	}
	return keys, rows.Err()
}

func fallbackBrowseSort(q core.BrowseQuery, alias string) indexedSortPage {
	term := q.SortTerms[0]
	dir, suffix := " ASC", "_asc"
	if term.Desc {
		dir, suffix = " DESC", "_desc"
	}
	if term.Scope == "" && term.Sort == core.SortYear && q.Filter.Type != "" {
		return indexedSortPage{"catalog_browse_mixed_year", alias + ".year" + dir + ", " + alias + ".sort_title" + dir + ", " + alias + ".key" + dir}
	}
	if term.Sort == core.SortTitle && alias == "t" && q.Filter.Type != "" {
		return indexedSortPage{"catalog_browse_mixed_title", "t.sort_title" + dir + ", t.key" + dir}
	}
	if term.Sort == core.SortTitle && alias == "s" {
		return indexedSortPage{"catalog_browse_mixed_title", "s.sort_title" + dir + ", s.key" + dir}
	}
	if term.Sort == core.SortTitle && alias == "e" {
		return indexedSortPage{"catalog_titles_episode_name" + suffix, "e.sort_title" + dir + ", e.key ASC"}
	}
	if term.Scope == "" && term.Sort == core.SortAdded && alias == "e" {
		return indexedSortPage{"catalog_titles_episode_date" + suffix, "e.released_ts" + dir + ", e.key ASC"}
	}
	return indexedSortPage{order: alias + ".key" + dir}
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

func sortCandidateTotal(unknown bool, total int) int {
	if unknown {
		return 0
	}
	return total
}

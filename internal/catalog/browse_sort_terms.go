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
	if len(q.SortTerms) == 0 {
		return q
	}
	first := q.SortTerms[0]
	for i, term := range q.SortTerms {
		if term.Scope != "" || term.Sort == core.SortRandom || term.Sort == core.SortIndex ||
			(term.Sort.IsLastViewed() && len(q.SortTerms) != 1) ||
			(i > 0 && (term.Sort == core.SortAdded || term.MissingLast)) ||
			(q.Filter.Type == core.TypeSeason && (term.Sort == core.SortAdded || term.Sort == core.SortReleased)) {
			return q
		}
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
	for _, term := range q.SortTerms[1:] {
		q.SecondarySorts = append(q.SecondarySorts, core.SortSpec{Sort: term.Sort, Desc: term.Desc})
	}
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
	from    string
	values  []string
	order   []string
	history string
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
			value = shuffleOrderSQL(target, randomSeed)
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
		if term.Desc {
			name += " DESC"
		} else {
			name += " ASC"
		}
		// Both engines must agree about missing parents and dates.
		result.order = append(result.order, name+" NULLS LAST")
	}
	keyOrder := "page_key ASC"
	if first := q.SortTerms[0]; first.Sort == core.SortReleased && !first.Desc {
		keyOrder = "page_key DESC"
	}
	result.order = append(result.order, keyOrder)
	return result
}

// Mix both halves of a packed rating key using integer arithmetic common to
// SQLite and PostgreSQL. Reduce each operand before multiplication.
func shuffleOrderSQL(alias string, seed int64) string {
	const modulus = 2147483647
	mixed := (uint64(seed) ^ uint64(seed)>>32) % modulus
	factor := (mixed*48271+104729)%(modulus-1) + 1
	return fmt.Sprintf("(((%[1]s.key %% %[2]d) * %[3]d + (%[1]s.key / %[2]d) * 48271) %% %[2]d)", alias, modulus, factor)
}

func (c *Catalog) browseSortTermPage(ctx context.Context, q core.BrowseQuery, alias, from, where string, args []any, offset, limit int) ([]core.Title, error) {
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

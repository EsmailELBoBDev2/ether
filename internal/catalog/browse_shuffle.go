package catalog

import (
	"context"
	"strings"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
)

const shuffleRange = 2147483647
const shuffleIndex = "catalog_titles_shuffle_order"

// The fixed permutation lets a seeded shuffle make two index range walks.
// Each seed chooses where to start within that permutation.
func shuffleRank(alias string) string {
	key := "key"
	if alias != "" {
		key = alias + ".key"
	}
	return "((" + key + "%2147483647)*1103515245+(" + key + "/2147483647)*48271)%2147483647"
}

func init() {
	store.Register("catalog_browse_shuffle", 1, "CREATE INDEX "+shuffleIndex+" ON catalog_titles (("+shuffleRank("")+"),key);")
}

func shufflePivot(seed int64) int64 {
	mixed := uint64(seed) + 0x9e3779b97f4a7c15
	mixed = (mixed ^ mixed>>30) * 0xbf58476d1ce4e5b9
	mixed = (mixed ^ mixed>>27) * 0x94d049bb133111eb
	return int64((mixed ^ mixed>>31) % shuffleRange)
}

func (c *Catalog) browseShufflePage(ctx context.Context, q core.BrowseQuery, alias, from, where string, args []any, offset, limit int) ([]core.Title, error) {
	term := q.SortTerms[0]
	seed := term.Seed
	if !term.Seeded {
		seed = c.browseShuffleSeed(ctx, q)
	}
	pivot := shufflePivot(seed)
	rank := shuffleRank(alias)
	// Let SQLite use the shuffle index for its ordered walk. When an
	// existing source constraint supplies its own index, keep that plan.
	if !strings.Contains(from, " INDEXED BY ") {
		from = strings.Replace(from, "catalog_titles "+alias, "catalog_titles "+alias+c.indexedBy(shuffleIndex), 1)
	}
	first, second, dir := ">=", "<", " ASC"
	if term.Desc {
		first, second, dir = "<=", ">", " DESC"
	}
	vals := append(append([]any{}, args...), pivot)
	order := "page_rank" + dir + ", page_key" + dir
	read := func(op string, offset, limit int) ([]core.Title, error) {
		page := "SELECT " + alias + ".key AS page_key," + rank + " AS page_rank FROM " + from +
			" WHERE " + where + " AND (" + rank + ")" + op + "? ORDER BY " + order + " LIMIT ? OFFSET ?"
		return c.queryPagedTitles(ctx, "SELECT "+prefixedCols("result")+" FROM ("+page+") p JOIN catalog_titles result ON result.key=p.page_key ORDER BY "+order,
			append(append([]any{}, vals...), limit, offset)...)
	}
	items, err := read(first, offset, limit)
	if err != nil || len(items) == limit {
		return items, err
	}
	remainder := 0
	if offset != 0 && len(items) == 0 {
		var count int
		if err := c.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+from+" WHERE "+where+" AND ("+rank+")"+first+"?", vals...).Scan(&count); err != nil {
			return nil, err
		}
		remainder = max(offset-count, 0)
	}
	tail, err := read(second, remainder, limit-len(items))
	return append(items, tail...), err
}

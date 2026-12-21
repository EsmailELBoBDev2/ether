package catalog

import (
	"context"
	"database/sql"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
)

type progressReleaseFactsKey struct{ catalog *Catalog }

type progressReleaseFacts struct {
	gen    uint64
	at     int64
	reader *sql.DB
	rows   map[progressChild][]titleFactRow
}

type progressChild struct {
	key core.RatingKey
	typ core.MediaType
}

// WithProgressReleaseFacts batches the full fact projection for the mirrored
// children of cold series entering the legacy deck walk. The walk still
// chooses which seasons and episodes to read and can refresh them as before.
func (c *Catalog) WithProgressReleaseFacts(ctx context.Context, shows []core.RatingKey) context.Context {
	if len(shows) < 2 {
		return ctx
	}
	gen, minute := c.writeGen.Load(), c.minuteBucket()
	var cold []core.RatingKey
	c.cacheMu.RLock()
	for _, show := range uniqueRatingKeys(shows) {
		if show.Kind() != core.KindShow {
			continue
		}
		entry, ok := c.grandCache[show]
		if !ok || entry.gen != gen || entry.minute != minute || core.ColdDetail(ctx, show) || core.CompleteEpisodeList(ctx, show) {
			cold = append(cold, show)
		}
	}
	c.cacheMu.RUnlock()
	if len(cold) < 2 {
		return ctx
	}
	// Bound speculative reads of very large episode trees. The deck's
	// original per-show reads remain available if the batch cannot be built.
	const maxChildren = 10000
	const children = "t.type IN ('season','episode')"
	q := "WITH requested(show_key) AS (" + jsonIntegerRows(c.db) + ")" +
		" SELECT t.key,t.type FROM requested CROSS JOIN catalog_titles t" + c.indexedBy("catalog_titles_show") +
		" ON t.show_key=requested.show_key WHERE " + children
	if store.DialectOf(c.db) == store.Postgres {
		q = "SELECT child.key,child.type FROM " + pgKeySource +
			" CROSS JOIN LATERAL (SELECT t.key,t.type FROM catalog_titles t" +
			" WHERE t.show_key=keys.key AND " + children + " OFFSET 0) child"
	}
	now, _ := c.snapshotTimeAndGeneration(ctx)
	batch := progressReleaseFacts{
		gen: gen, at: now.Unix(), reader: c.metadataReader(ctx),
		rows: make(map[progressChild][]titleFactRow),
	}
	rows, err := store.QueryRead(ctx, batch.reader, q+" LIMIT ?", ratingKeyJSON(cold), maxChildren+1)
	if err != nil {
		return ctx
	}
	defer rows.Close()
	var items []core.Title
	var keys []any
	idx := make(map[core.RatingKey][]int)
	for rows.Next() {
		var item core.Title
		if err := rows.Scan(&item.Key, &item.Type); err != nil {
			return ctx
		}
		if len(keys) == maxChildren {
			return ctx
		}
		batch.rows[progressChild{item.Key, item.Type}] = nil
		idx[item.Key] = []int{len(items)}
		items = append(items, item)
		keys = append(keys, int64(item.Key))
	}
	if rows.Err() != nil || len(keys) == 0 {
		return ctx
	}
	_ = rows.Close()
	if err := c.readTitleFactRows(ctx, items, idx, keys, factsFull|factAirAdded, func(row titleFactRow) error {
		child := progressChild{row.key, items[idx[row.key][0]].Type}
		batch.rows[child] = append(batch.rows[child], row)
		return nil
	}); err != nil || c.writeGen.Load() != gen {
		return ctx
	}
	return context.WithValue(ctx, progressReleaseFactsKey{c}, batch)
}

func (c *Catalog) applyProgressReleaseFacts(ctx context.Context, items []core.Title, idx map[core.RatingKey][]int, keys []any, set factSet, visit func(titleFactRow) error) ([]any, error) {
	batch, ok := ctx.Value(progressReleaseFactsKey{c}).(progressReleaseFacts)
	if !ok || set != factsFull|factAirAdded || batch.gen != c.writeGen.Load() || batch.reader != c.metadataReader(ctx) {
		return keys, nil
	}
	// Air-added facts depend on the same clock as the normal projection.
	now, _ := c.snapshotTimeAndGeneration(ctx)
	if batch.at != now.Unix() {
		return keys, nil
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var missing []any
	for _, arg := range keys {
		key := core.RatingKey(arg.(int64))
		facts, found := batch.rows[progressChild{key, items[idx[key][0]].Type}]
		if !found {
			missing = append(missing, arg)
			continue
		}
		for _, fact := range facts {
			if err := visit(fact); err != nil {
				return nil, err
			}
		}
	}
	return missing, nil
}

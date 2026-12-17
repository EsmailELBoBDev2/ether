package catalog

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
)

func init() {
	store.Register("catalog", 102, `CREATE TABLE catalog_detail_lists (
		source TEXT NOT NULL,
		id BIGINT NOT NULL,
		fetched_at BIGINT NOT NULL,
		items TEXT NOT NULL,
		PRIMARY KEY(source, id)
	);`)
}

func (c *Catalog) loadDetailList(ctx context.Context, source string, id int64) ([]core.RatingKey, time.Time, error) {
	var at int64
	var encoded string
	err := c.metadataReader(ctx).QueryRowContext(ctx, `SELECT fetched_at, items FROM catalog_detail_lists WHERE source=? AND id=?`, source, id).Scan(&at, &encoded)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, time.Time{}, nil
	}
	if err != nil {
		return nil, time.Time{}, err
	}
	var keys []core.RatingKey
	err = json.Unmarshal([]byte(encoded), &keys)
	return keys, time.Unix(at, 0), err
}

// saveDetailList publishes membership only once its summaries can be read.
func (c *Catalog) saveDetailList(ctx context.Context, source string, id int64, items []core.Title) error {
	if err := c.upsertSummaryBatch(ctx, items, false, true); err != nil {
		return err
	}
	_, err := c.db.ExecContext(ctx, `INSERT INTO catalog_detail_lists(source,id,fetched_at,items) VALUES(?,?,?,?)
		ON CONFLICT(source,id) DO UPDATE SET fetched_at=excluded.fetched_at, items=excluded.items`,
		source, id, c.now().Unix(), ratingKeyJSON(keyList(items)))
	return err
}

func (c *Catalog) detailListTitles(ctx context.Context, keys []core.RatingKey) ([]core.Title, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	where, args := c.keyMembership("key", false, keys)
	items, err := c.queryTitlesUnfiltered(ctx, `SELECT `+titleCols+` FROM catalog_titles WHERE `+where, args...)
	if err != nil {
		return nil, err
	}
	byKey := make(map[core.RatingKey]core.Title, len(items))
	for _, item := range items {
		byKey[item.Key] = item
	}
	out := make([]core.Title, 0, len(items))
	policy := c.visibilityFor(ctx)
	for _, key := range keys {
		if item, ok := byKey[key]; ok && c.visibleFor(ctx, policy, &item) {
			out = append(out, item)
		}
	}
	return out, nil
}

// DetailCollection reads the last TMDB membership. Older mirrors can serve
// their known members while the existing collection fill obtains the parts.
func (c *Catalog) DetailCollection(ctx context.Context, id int64) (string, []core.Title, error) {
	keys, at, err := c.loadDetailList(ctx, "collection", id)
	if err != nil {
		return "", nil, err
	}
	refreshKey := fmt.Sprintf("collection-refresh:%d", id)
	if c.TMDBConfigured() && c.now().Sub(at) >= collectionRefreshAfter && !c.refreshMissed(refreshKey) {
		_ = c.hydrate(ctx, refreshKey, 0, func(bg context.Context) error {
			_, _, err := c.fetchCollection(core.WithoutCatalogViewer(bg), id)
			return err
		})
	}
	var name string
	err = c.metadataReader(ctx).QueryRowContext(ctx, `SELECT name FROM catalog_collections WHERE tmdb_id=?`, id).Scan(&name)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", nil, err
	}
	if !at.IsZero() {
		items, err := c.detailListTitles(ctx, keys)
		return name, items, err
	}
	items, err := c.queryTitlesUnfiltered(ctx, `SELECT `+titleCols+` FROM catalog_titles WHERE collection_id=? AND type='movie'`, id)
	if err != nil {
		return name, nil, err
	}
	policy := c.visibilityFor(ctx)
	out := items[:0]
	for _, item := range items {
		if c.visibleFor(ctx, policy, &item) {
			out = append(out, item)
		}
	}
	return name, out, nil
}

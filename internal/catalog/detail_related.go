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
		name TEXT NOT NULL,
		items TEXT NOT NULL,
		PRIMARY KEY(source, id)
	);`)
}

func (c *Catalog) loadDetailList(ctx context.Context, source string, id int64) ([]core.RatingKey, time.Time, string, error) {
	var at int64
	var name, encoded string
	err := c.metadataReader(ctx).QueryRowContext(ctx, `SELECT fetched_at, name, items FROM catalog_detail_lists WHERE source=? AND id=?`, source, id).Scan(&at, &name, &encoded)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, time.Time{}, "", nil
	}
	if err != nil {
		return nil, time.Time{}, "", err
	}
	var keys []core.RatingKey
	err = json.Unmarshal([]byte(encoded), &keys)
	return keys, time.Unix(at, 0), name, err
}

// saveDetailList publishes membership only once its summaries can be read.
func (c *Catalog) saveDetailList(ctx context.Context, source string, id int64, name string, items []core.Title) error {
	list := fmt.Sprintf("detail:%s:%d", source, id)
	stored, err := c.storedKeys(ctx, items, false)
	if err != nil {
		return err
	}
	if source == "collection" || len(stored) < len(items) || c.listMirrorDue(list) {
		if err := c.upsertSummaryBatch(ctx, items, false, true); err != nil {
			return err
		}
		c.stampListMirrored(list)
	}
	_, err = c.db.ExecContext(ctx, `INSERT INTO catalog_detail_lists(source,id,fetched_at,name,items) VALUES(?,?,?,?,?)
		ON CONFLICT(source,id) DO UPDATE SET fetched_at=excluded.fetched_at, name=excluded.name, items=excluded.items`,
		source, id, c.now().Unix(), name, ratingKeyJSON(keyList(items)))
	return err
}

func (c *Catalog) readDetailListTitles(ctx context.Context, keys []core.RatingKey) ([]core.Title, error) {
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
	for _, key := range keys {
		if item, ok := byKey[key]; ok {
			out = append(out, item)
		}
	}
	return out, nil
}

// DetailCollection reads the last TMDB membership. Older mirrors can serve
// their known members while the existing collection fill obtains the parts.
func (c *Catalog) DetailCollection(ctx context.Context, viewer *core.User, id int64) (string, []core.Title, error) {
	keys, at, name, err := c.loadDetailList(ctx, "collection", id)
	if err != nil {
		return "", nil, err
	}
	refreshKey := fmt.Sprintf("collection-refresh:%d", id)
	if c.TMDBConfigured() && c.now().Sub(at) >= collectionRefreshAfter && !c.refreshMissed(refreshKey) {
		_ = c.hydrate(ctx, refreshKey, 0, func(bg context.Context) error {
			_, _, err := c.fetchCollection(core.WithoutCatalogViewer(bg), id, true)
			return err
		})
	}
	if !at.IsZero() {
		items, err := c.readDetailListTitles(ctx, keys)
		return name, c.visibleDetailCollection(ctx, viewer, items), err
	}
	err = c.metadataReader(ctx).QueryRowContext(ctx, `SELECT name FROM catalog_collections WHERE tmdb_id=?`, id).Scan(&name)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", nil, err
	}
	items, err := c.queryTitlesUnfiltered(ctx, `SELECT `+titleCols+` FROM catalog_titles WHERE collection_id=? AND type='movie'`, id)
	if err != nil {
		return name, nil, err
	}
	if name == "" && len(items) > 0 {
		name = items[0].CollectionName
	}
	return name, c.visibleDetailCollection(ctx, viewer, items), nil
}

func (c *Catalog) visibleDetailCollection(ctx context.Context, viewer *core.User, items []core.Title) []core.Title {
	ctx = core.WithDetailCollectionPolicy(c.PrepareVisibilityEvidence(ctx, viewer, items))
	policy := c.visibilityFor(ctx)
	out := items[:0]
	for _, item := range items {
		if c.visibleFor(ctx, policy, &item) {
			out = append(out, item)
		}
	}
	return out
}

// DetailMatches reads the two sources separately. A cold or stale shelf
// queues the existing asynchronous fill and returns the stored rows.
func (c *Catalog) DetailMatches(ctx context.Context, viewer *core.User, key core.RatingKey) (similar, recommendations []core.Title, err error) {
	key, ok := crowdKey(key)
	if !ok {
		return nil, nil, core.ErrNotFound
	}
	similarKeys, similarAt, _, simErr := c.loadDetailList(ctx, "similar", int64(key))
	recKeys, recAt, _, recErr := c.loadDetailList(ctx, "recommendations", int64(key))
	if c.TMDBConfigured() && !c.refreshMissed("similar:"+key.String()) &&
		(simErr == nil && c.now().Sub(similarAt) >= c.listTTL || recErr == nil && c.now().Sub(recAt) >= c.listTTL) {
		_, _ = c.refreshSimilar(ctx, key, 0)
	}
	if recErr == nil && recAt.IsZero() {
		// Movie/show hydration already persists this source. Use its order
		// until the first separate detail snapshot has been filled.
		recKeys, _, _, recErr = c.loadCrowd(ctx, key, 1)
	}
	items, err := c.readDetailListTitles(ctx, append(append([]core.RatingKey(nil), similarKeys...), recKeys...))
	if err != nil {
		return nil, nil, err
	}
	ctx = c.PrepareVisibilityEvidence(ctx, viewer, items)
	byKey := make(map[core.RatingKey]core.Title, len(items))
	for _, item := range c.releasedTitles(ctx, items) {
		byKey[item.Key] = item
	}
	selectItems := func(keys []core.RatingKey) []core.Title {
		var out []core.Title
		for _, key := range keys {
			if item, ok := byKey[key]; ok {
				out = append(out, item)
			}
		}
		return out
	}
	return selectItems(similarKeys), selectItems(recKeys), errors.Join(simErr, recErr)
}

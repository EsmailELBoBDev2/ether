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

// DetailMatches reads both published sources and the legacy recommendation
// fallback together. A cold or stale shelf queues the asynchronous fill.
func (c *Catalog) DetailMatches(ctx context.Context, viewer *core.User, key core.RatingKey) (similar, recommendations []core.Title, err error) {
	key, ok := crowdKey(key)
	if !ok {
		return nil, nil, core.ErrNotFound
	}
	var similarAt, recAt sql.NullInt64
	var similarJSON, recJSON, legacy sql.NullString
	err = c.metadataReader(ctx).QueryRowContext(ctx, `SELECT s.fetched_at,s.items,r.fetched_at,r.items,l.recs
		FROM (SELECT CAST(? AS BIGINT) AS id) k
		LEFT JOIN catalog_detail_lists s ON s.source='similar' AND s.id=k.id
		LEFT JOIN catalog_detail_lists r ON r.source='recommendations' AND r.id=k.id
		LEFT JOIN catalog_crowd l ON r.id IS NULL AND l.key=k.id`, int64(key)).
		Scan(&similarAt, &similarJSON, &recAt, &recJSON, &legacy)
	if err != nil {
		return nil, nil, err
	}
	stale := func(at sql.NullInt64) bool {
		return !at.Valid || c.now().Sub(time.Unix(at.Int64, 0)) >= c.listTTL
	}
	var similarKeys, recKeys []core.RatingKey
	var simErr, recErr error
	if similarJSON.Valid {
		simErr = json.Unmarshal([]byte(similarJSON.String), &similarKeys)
	}
	if recJSON.Valid {
		recErr = json.Unmarshal([]byte(recJSON.String), &recKeys)
	} else if legacy.Valid {
		recKeys = decodeCrowdKeys(legacy.String)
	}
	if c.TMDBConfigured() && !c.refreshMissed("similar:"+key.String()) &&
		(simErr == nil && stale(similarAt) || recErr == nil && stale(recAt)) {
		_, _ = c.refreshSimilar(ctx, key, 0)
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

package catalog

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
)

func init() {
	store.Register("catalog", 98, `
CREATE INDEX catalog_identity_alias_canonical ON catalog_identity_alias(canonical_key,old_key);
CREATE TABLE catalog_alias_repair (id INTEGER PRIMARY KEY, last_key BIGINT NOT NULL);
INSERT INTO catalog_alias_repair(id,last_key) VALUES (1,0);`)
}

const packedCatalogTitle = `tmdb_id>0 AND (type='movie' AND key=1000000000000000+tmdb_id OR type='show' AND key=2000000000000000+tmdb_id)`

func packedWriteKeys(titles []core.Title) []core.RatingKey {
	var keys []core.RatingKey
	for _, t := range titles {
		if t.IDs.TMDB > 0 && !t.Key.Allocated() && t.Key.Kind() == sourceTitleKind(t.Type) && t.Key == packedTitleKey(t.Type, t.IDs.TMDB) {
			keys = append(keys, t.Key)
		}
	}
	return keys
}

type sourceAliasWrite struct {
	old, next core.Title
	after     func()
}

func (c *Catalog) reconcilePackedWrites(ctx context.Context, tx *sql.Tx, keys []core.RatingKey) ([]sourceAliasWrite, error) {
	var writes []sourceAliasWrite
	for batch := range slices.Chunk(keys, 500) {
		found, err := c.reconcilePackedBatch(ctx, tx, batch)
		if err != nil {
			return nil, err
		}
		writes = append(writes, found...)
	}
	return writes, nil
}

func (c *Catalog) reconcilePackedBatch(ctx context.Context, tx *sql.Tx, keys []core.RatingKey) ([]sourceAliasWrite, error) {
	args := make([]any, len(keys))
	for i, key := range keys {
		args[i] = int64(key)
	}
	// Each leg probes an existing external-ID index. Include reservations made
	// by source summaries that have no catalog_titles row yet.
	rows, err := tx.QueryContext(ctx, `WITH canon AS (
		SELECT key,type,tmdb_id,imdb,tvdb,CASE type WHEN 'movie' THEN 1 ELSE 2 END AS kind
		FROM catalog_titles WHERE key IN (`+placeholders(len(keys))+`) AND adult=0 AND manual_type='' AND `+packedCatalogTitle+`
	), matches AS (
		SELECT o.key AS old_key,c.key AS canonical_key FROM canon c JOIN catalog_titles o ON o.imdb=c.imdb AND o.type=c.type WHERE c.imdb<>''
		UNION
		SELECT o.key,c.key FROM canon c JOIN catalog_titles o ON o.tvdb=c.tvdb AND o.type=c.type WHERE c.tvdb>0
		UNION
		SELECT o.key,c.key FROM canon c JOIN catalog_titles o ON o.tmdb_id=c.tmdb_id AND o.type=c.type
		UNION
		SELECT i.key,c.key FROM canon c JOIN catalog_identity i ON i.kind=c.kind AND i.provider='@imdb' AND i.provider_id=LOWER(c.imdb) WHERE c.imdb<>''
		UNION
		SELECT i.key,c.key FROM canon c JOIN catalog_identity i ON i.kind=c.kind AND i.provider IN ('@tvdb','tvdb') AND i.provider_id=CAST(c.tvdb AS TEXT) WHERE c.tvdb>0
	)
	SELECT m.old_key,m.canonical_key FROM matches m JOIN canon c ON c.key=m.canonical_key
	WHERE m.old_key>c.kind*1000000000000000+900000000000000
	AND m.old_key<c.kind*1000000000000000+900000250000000
	AND NOT EXISTS (SELECT 1 FROM catalog_identity_alias a WHERE a.old_key=m.old_key)
	ORDER BY m.canonical_key,m.old_key`, args...)
	if err != nil {
		return nil, err
	}
	type pair struct{ old, next core.RatingKey }
	var pairs []pair
	for rows.Next() {
		var p pair
		if err := rows.Scan(&p.old, &p.next); err != nil {
			rows.Close()
			return nil, err
		}
		pairs = append(pairs, p)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	var writes []sourceAliasWrite
	for _, p := range pairs {
		write, err := c.reconcilePackedPair(ctx, tx, p.old, p.next)
		if err != nil {
			return nil, err
		}
		if write.old.Key != 0 {
			writes = append(writes, write)
		}
	}
	return writes, nil
}

func (c *Catalog) reconcilePackedPair(ctx context.Context, tx *sql.Tx, from, to core.RatingKey) (sourceAliasWrite, error) {
	var skip sourceAliasWrite
	// Acquire title rows in canonical/allocated order, including on upgrade.
	pg := store.DialectOf(c.db) == store.Postgres
	if _, _, err := lockTitleRow(ctx, tx, to, pg); err != nil {
		return skip, err
	}
	if _, manual, err := lockTitleRow(ctx, tx, from, pg); err != nil || manual != "" {
		return skip, err
	}
	if key, err := sourceAliasKey(ctx, tx, from); err != nil || key != from {
		return skip, err
	}
	next, err := scanTitle(tx.QueryRowContext(ctx, `SELECT `+titleCols+` FROM catalog_titles WHERE key=? AND adult=0 AND manual_type='' AND `+packedCatalogTitle, to))
	if errors.Is(err, sql.ErrNoRows) {
		return skip, nil
	}
	if err != nil {
		return skip, err
	}
	old, err := scanTitle(tx.QueryRowContext(ctx, `SELECT `+titleCols+` FROM catalog_titles WHERE key=?`, from))
	if errors.Is(err, sql.ErrNoRows) {
		old = &storedTitle{t: core.Title{Key: from, Type: next.t.Type}}
	} else if err != nil {
		return skip, err
	}
	if old.t.Type != next.t.Type || !matchIdentity(old.t.IDs, next.t.IDs).compatible() {
		return skip, nil
	}
	// A stored TMDB ID disambiguates shared IMDb/TVDB IDs. Otherwise skip an
	// ambiguous match even when the competing title is outside this batch.
	if old.t.IDs.TMDB == 0 {
		var ambiguous bool
		err := tx.QueryRowContext(ctx, `SELECT EXISTS (
			SELECT 1 FROM catalog_titles WHERE key<>? AND type=? AND manual_type='' AND `+packedCatalogTitle+`
			AND ((imdb<>'' AND imdb=?) OR (tvdb>0 AND tvdb=?)))`,
			to, next.t.Type, next.t.IDs.IMDB, next.t.IDs.TVDB).Scan(&ambiguous)
		if err != nil || ambiguous {
			return skip, err
		}
	}
	ranges := []core.TitleKeyRange{{First: int64(from), Last: int64(from), Delta: int64(to - from)}}
	if next.t.Type == core.TypeShow {
		oldLayout, err := storedAliasLayout(ctx, tx, from)
		if err != nil {
			return skip, err
		}
		nextLayout, err := storedAliasLayout(ctx, tx, to)
		if err != nil {
			return skip, err
		}
		ranges = appendEpisodeMatchRanges(ranges, oldLayout, nextLayout)
	}
	after, err := c.linkSourceAlias(ctx, tx, &old.t, &next.t, ranges)
	return sourceAliasWrite{old.t, next.t, after}, err
}

// Use the committed identity coordinates visible to this transaction. An
// unmatched allocated child keeps its key and follows the canonical parent.
func storedAliasLayout(ctx context.Context, tx *sql.Tx, show core.RatingKey) (EpisodeLayout, error) {
	layout := EpisodeLayout{Seasons: make(map[int]core.RatingKey)}
	rows, err := tx.QueryContext(ctx, `SELECT key,type,season,episode,tmdb_id,imdb,tvdb FROM catalog_titles
	WHERE show_key=? AND type IN ('season','episode') AND `+searchWithoutAlias("catalog_titles.key")+` ORDER BY season,episode,key`, show)
	if err != nil {
		return layout, err
	}
	defer rows.Close()
	for rows.Next() {
		var ep EpisodeCoordinate
		var typ core.MediaType
		if err := rows.Scan(&ep.Key, &typ, &ep.Season, &ep.Episode, &ep.IDs.TMDB, &ep.IDs.IMDB, &ep.IDs.TVDB); err != nil {
			return layout, err
		}
		if typ == core.TypeSeason {
			layout.Seasons[ep.Season] = ep.Key
		} else {
			layout.Episodes = append(layout.Episodes, ep)
		}
	}
	return layout, rows.Err()
}

func (c *Catalog) publishSourceAliases(ctx context.Context, writes []sourceAliasWrite, titles []core.Title) {
	for _, write := range writes {
		titles = append(titles, write.old, write.next)
	}
	c.noteSearchWrites(ctx, titles)
	for _, write := range writes {
		if write.after != nil {
			write.after()
		}
	}
}

// RepairSourceAliases resumes the migration-96 backfill. Each transaction
// advances the cursor with its alias and binding writes, so retries are safe.
func (c *Catalog) RepairSourceAliases(ctx context.Context) error {
	// Keep the SQLite writer available between batches of binding moves.
	const batchSize = 100
	for {
		var writes []sourceAliasWrite
		done := false
		_, err := c.runWriteChunk(ctx, 0, func(ctx context.Context, tx *sql.Tx) error {
			if err := store.LockKey(ctx, store.DialectOf(c.db), tx, "catalog-alias-repair"); err != nil {
				return err
			}
			var last core.RatingKey
			err := tx.QueryRowContext(ctx, `SELECT last_key FROM catalog_alias_repair WHERE id=1`).Scan(&last)
			if errors.Is(err, sql.ErrNoRows) {
				done = true
				return nil
			}
			if err != nil {
				return err
			}
			rows, err := tx.QueryContext(ctx, `SELECT key FROM catalog_titles WHERE key>? AND `+packedCatalogTitle+` ORDER BY key LIMIT ?`, last, batchSize)
			if err != nil {
				return err
			}
			var keys []core.RatingKey
			for rows.Next() {
				if err := rows.Scan(&last); err != nil {
					rows.Close()
					return err
				}
				keys = append(keys, last)
			}
			err = rows.Err()
			rows.Close()
			if err != nil {
				return err
			}
			writes, err = c.reconcilePackedWrites(ctx, tx, keys)
			if err != nil {
				return err
			}
			done = len(keys) < batchSize
			if done {
				_, err = tx.ExecContext(ctx, `DELETE FROM catalog_alias_repair WHERE id=1`)
			} else {
				_, err = tx.ExecContext(ctx, `UPDATE catalog_alias_repair SET last_key=? WHERE id=1`, last)
			}
			return err
		})
		if err != nil {
			return fmt.Errorf("catalog alias repair: %w", err)
		}
		if len(writes) > 0 {
			c.writeGen.Add(1)
			c.publishSourceAliases(ctx, writes, nil)
		}
		if done {
			return nil
		}
	}
}

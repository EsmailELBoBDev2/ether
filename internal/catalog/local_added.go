package catalog

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
)

// A title entered this library when its first matched file was indexed.
// A NULL timestamp keeps unknown dates last in either sort direction.
func localRootAddedSQL(alias string, library int64) string {
	return fmt.Sprintf(`(SELECT MIN(NULLIF(lf.created_at,0)) FROM local_files lf
		JOIN local_roots lr ON lr.id=lf.root_id WHERE lr.library_id=%d
		AND lf.match_state='matched' AND lf.title_key<>0 AND lf.title_key=%s.key)`, library, alias)
}

// LocalFileAddedTimes returns file timestamps for the requested library page.
// Dates are scoped to that library even when the same title has files in others.
func (c *Catalog) LocalFileAddedTimes(ctx context.Context, library core.LibraryID, keys []core.RatingKey) (map[core.RatingKey]int64, error) {
	var catalogKeys []core.RatingKey
	var personal []int64
	for _, key := range keys {
		if id, ok := key.LocalFileID(); ok {
			personal = append(personal, id)
		} else if !key.IsLocalFolderKey() {
			catalogKeys = append(catalogKeys, key)
		}
	}
	out := make(map[core.RatingKey]int64, len(keys))
	const childAdded = `(SELECT MIN(NULLIF(lf.created_at,0)) FROM local_files lf
		JOIN local_roots lr ON lr.id=lf.root_id
		JOIN local_file_episodes lfe ON lfe.file_id=lf.id
		WHERE lr.library_id=? AND lf.match_state='matched' AND lf.title_key<>0 AND lf.title_key=t.show_key
		AND lfe.season=t.season AND (t.type='season' OR lfe.episode=t.episode))`
	for batch := range store.Chunks(catalogKeys, 200) {
		args := make([]any, 0, len(batch)+1)
		args = append(args, library)
		for _, key := range batch {
			args = append(args, key)
		}
		rows, err := c.db.QueryContext(ctx, `SELECT t.key, COALESCE(CASE WHEN t.type IN ('season','episode') THEN `+
			childAdded+` ELSE `+localRootAddedSQL("t", int64(library))+` END,0)
			FROM catalog_titles t WHERE t.key IN (`+placeholders(len(batch))+`)`, args...)
		if err != nil {
			return nil, err
		}
		if err := scanLocalAddedTimes(rows, out); err != nil {
			return nil, err
		}
	}
	for batch := range store.Chunks(personal, 200) {
		args := make([]any, 0, len(batch)+1)
		args = append(args, library)
		for _, id := range batch {
			args = append(args, id)
		}
		rows, err := c.db.QueryContext(ctx, `SELECT lf.id, lf.created_at FROM local_personal p
			JOIN local_files lf ON lf.id=p.file_id JOIN local_roots lr ON lr.id=lf.root_id
			WHERE lr.library_id=? AND lf.id IN (`+placeholders(len(batch))+`)`, args...)
		if err != nil {
			return nil, err
		}
		files := make(map[int64]int64, len(batch))
		if err := scanLocalAddedTimes(rows, files); err != nil {
			return nil, err
		}
		for id, added := range files {
			out[core.LocalKey(id)] = added
		}
	}
	return out, nil
}

func scanLocalAddedTimes[K ~int64](rows *sql.Rows, out map[K]int64) error {
	defer rows.Close()
	for rows.Next() {
		var key K
		var added int64
		if err := rows.Scan(&key, &added); err != nil {
			return err
		}
		out[key] = added
	}
	return rows.Err()
}

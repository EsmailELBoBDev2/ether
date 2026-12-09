package pluginitems

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/braedonsaunders/ether/internal/store"
)

const collectionAnchorStride = 256

func init() {
	store.Register("pluginitems", 37, `
CREATE TABLE IF NOT EXISTS plugin_collection_anchors (
    collection_id BIGINT NOT NULL,
    library_id BIGINT NOT NULL,
    scope TEXT NOT NULL,
    ordering TEXT NOT NULL,
    ordinal BIGINT NOT NULL,
    item_ref TEXT NOT NULL,
    sort_title TEXT NOT NULL,
    sort_int BIGINT NOT NULL,
    sort_float DOUBLE PRECISION NOT NULL,
    PRIMARY KEY(collection_id,library_id,scope,ordering,ordinal)
);
CREATE TABLE IF NOT EXISTS plugin_collection_anchor_state (
    collection_id BIGINT PRIMARY KEY,
    valid INTEGER NOT NULL
);
`)
}

func rebuildCollectionAnchors(ctx context.Context, tx *sql.Tx, id int64, hasItems bool) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM plugin_collection_anchors WHERE collection_id=?`, id); err != nil {
		return err
	}
	if hasItems {
		for _, sortColumn := range []string{"sort_title", "idx", "added_at", "released", "year", "rating"} {
			for _, direction := range []string{"ASC", "DESC"} {
				iv, fv := "0", "0"
				if sortColumn == "rating" {
					fv = "rating"
				} else if sortColumn != "sort_title" {
					iv = sortColumn
				}
				stmt := fmt.Sprintf(`
INSERT INTO plugin_collection_anchors(collection_id,library_id,scope,ordering,ordinal,item_ref,sort_title,sort_int,sort_float)
SELECT ?,library_id,scope,?,ordinal,item_ref,sort_title,iv,fv FROM (
    SELECT library_id,scope,item_ref,sort_title,%s AS iv,%s AS fv,
           ROW_NUMBER() OVER(PARTITION BY library_id,scope ORDER BY %s %s,item_ref %s) AS ordinal
    FROM (
        SELECT *, 'all' AS scope FROM plugin_collection_items WHERE collection_id=? AND live=1
        UNION ALL SELECT *, 'level:' || level AS scope FROM plugin_collection_items WHERE collection_id=? AND live=1
        UNION ALL SELECT *, 'root' AS scope FROM plugin_collection_items WHERE collection_id=? AND live=1 AND parent_ref=''
    ) scopes
) ranked WHERE ordinal %% ?=0`, iv, fv, sortColumn, direction, direction)
				if _, err := tx.ExecContext(ctx, stmt, id, sortColumn+direction, id, id, id, collectionAnchorStride); err != nil {
					return err
				}
			}
		}
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO plugin_collection_anchor_state(collection_id,valid) VALUES(?,1)
		ON CONFLICT(collection_id) DO UPDATE SET valid=excluded.valid`, id)
	return err
}

func (s *Service) skipCollectionBrowse(ctx context.Context, q BrowseQuery, col, kind string, desc bool, attempt int, tally browseTallyInfo) (string, int, bool, error) {
	if !tally.totalExact || kind == "field" || kind == "last_viewed" || len(q.Levels) > 1 {
		return "", 0, false, nil
	}
	target := q.CollectionOffset
	if target == 0 && q.Cursor == "" {
		target = attempt
	}
	if target < attempt {
		return "", 0, false, nil
	}
	if target >= tally.total {
		return "", max(0, tally.total-(target-attempt)), true, nil
	}
	scope := "root"
	switch {
	case len(q.Levels) == 1:
		scope = "level:" + q.Levels[0]
	case q.Level != "":
		scope = "level:" + q.Level
	case q.AnyLevel:
		scope = "all"
	}
	direction := "ASC"
	if desc {
		direction = "DESC"
	}
	var at int
	var ref string
	var value browseSortValue
	if target >= collectionAnchorStride {
		err := s.db.QueryRowContext(ctx, `SELECT ordinal,item_ref,sort_title,sort_int,sort_float
			FROM plugin_collection_anchors WHERE collection_id=? AND library_id=? AND scope=?
			AND ordering=? AND ordinal<=?
			AND EXISTS(SELECT 1 FROM plugin_collection_anchor_state WHERE collection_id=? AND valid=1)
			ORDER BY ordinal DESC LIMIT 1`, q.CollectionID, int64(q.LibraryID), scope, col+direction, target, q.CollectionID).
			Scan(&at, &ref, &value.Str, &value.Int, &value.Float)
		if errors.Is(err, sql.ErrNoRows) {
			return "", 0, false, nil
		}
		if err != nil {
			return "", 0, false, err
		}
	}
	q.Cursor = ""
	if at > 0 {
		q.Cursor = encodeBrowseCursor(newBrowseCursor(col, desc, ref, value))
	}
	if at == target {
		return q.Cursor, attempt, true, nil
	}
	q.Limit = target - at
	q.NoTotal = true
	q.CheapTotal = false
	page, err := s.Browse(ctx, q)
	if err != nil {
		return "", 0, false, err
	}
	if len(page.Items) != q.Limit {
		return "", 0, false, nil
	}
	return page.NextCursor, attempt, true, nil
}

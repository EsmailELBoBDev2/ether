package pluginitems

import (
	"context"
	"database/sql"
	"encoding/json"

	"github.com/braedonsaunders/ether/internal/contentrating"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
)

const titleRankProjectionDDL = `
ALTER TABLE plugin_items ADD COLUMN browse_display_level INTEGER NOT NULL DEFAULT 0;
ALTER TABLE plugin_items ADD COLUMN browse_rating_kind INTEGER NOT NULL DEFAULT 0;
ALTER TABLE plugin_items ADD COLUMN browse_item_index BIGINT NOT NULL DEFAULT 0;
ALTER TABLE plugin_items ADD COLUMN browse_disc BIGINT NOT NULL DEFAULT 1;
CREATE INDEX plugin_items_viewer_rating ON plugin_items(library_id, rating_level) WHERE rating_level>0;
`

func init() {
	store.Register("pluginitems", 61, "SELECT 1;")
	store.RegisterApply("pluginitems", 61, backfillTitleRankProjection)
}

func titleRankProjection(item core.KindItem) (displayLevel, ratingKind, index, disc int) {
	index, _ = extractIndexAndDisplay(item)
	rating := ItemContentRating(item.Fields)
	parsed := contentrating.Parse(rating)
	switch {
	case rating == "" || contentrating.IsNotRated(rating):
		ratingKind = 0
	case parsed.Country == "US":
		ratingKind = 1
	default:
		ratingKind = 2
	}
	return int(parsed.Level), ratingKind, index, max(1, extractDiscNumber(item))
}

func backfillTitleRankProjection(ctx context.Context, tx *sql.Tx) error {
	if _, err := tx.ExecContext(ctx, titleRankProjectionDDL); err != nil {
		return err
	}
	var after int64
	for {
		rows, err := tx.QueryContext(ctx, "SELECT seq, idx, fields, hints FROM plugin_items WHERE seq>? ORDER BY seq LIMIT 500", after)
		if err != nil {
			return err
		}
		type row struct {
			seq                      int64
			disc, level, kind, index int
		}
		var batch []row
		for rows.Next() {
			var r row
			var item core.KindItem
			var fields, hints string
			if err := rows.Scan(&r.seq, &item.Index, &fields, &hints); err != nil {
				rows.Close()
				return err
			}
			_ = json.Unmarshal([]byte(fields), &item.Fields)
			item.Hints = json.RawMessage(hints)
			r.level, r.kind, r.index, r.disc = titleRankProjection(item)
			batch = append(batch, r)
		}
		err = rows.Err()
		rows.Close()
		if err != nil || len(batch) == 0 {
			return err
		}
		for _, r := range batch {
			if r.level != 0 || r.kind != 0 || r.index != 0 || r.disc != 1 {
				if _, err := tx.ExecContext(ctx, "UPDATE plugin_items SET browse_display_level=?,browse_rating_kind=?,browse_item_index=?,browse_disc=? WHERE seq=?", r.level, r.kind, r.index, r.disc, r.seq); err != nil {
					return err
				}
			}
			after = r.seq
		}
	}
}

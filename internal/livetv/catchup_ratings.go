package livetv

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"
	"strings"

	"github.com/braedonsaunders/ether/internal/contentrating"
	"github.com/braedonsaunders/ether/internal/store"
)

const catchUpRatingSchema = `CREATE TABLE livetv_catchup_ratings (
	label TEXT PRIMARY KEY, level INTEGER NOT NULL
);`

func init() {
	const component = "livetv_catchup_ratings"
	store.RegisterAfter(component, "livetv")
	store.Register(component, 1, catchUpRatingSchema)
	store.RegisterApply(component, 1, func(ctx context.Context, tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, catchUpRatingSchema); err != nil {
			return err
		}
		return backfillCatchUpRatings(ctx, tx)
	})
	store.RegisterRestore(component, func(context.Context, *sql.Tx) (func(context.Context, *sql.Tx) error, error) {
		return backfillCatchUpRatings, nil
	})
}

func guideItemRating(d store.Dialect) string {
	if d == store.Postgres {
		return "(CAST(p.data AS json)->'item'->>'rating')"
	}
	return "json_extract(p.data,'$.item.rating')"
}

func backfillCatchUpRatings(ctx context.Context, tx *sql.Tx) error {
	rows, err := tx.QueryContext(ctx, "SELECT data FROM livetv_programmes")
	if err != nil {
		return err
	}
	seen := make(map[string]bool)
	var labels []string
	for rows.Next() {
		var raw []byte
		if err = rows.Scan(&raw); err != nil {
			break
		}
		var programme struct {
			Item struct {
				Rating string `json:"rating"`
			} `json:"item"`
		}
		if err = json.Unmarshal(raw, &programme); err != nil {
			break
		}
		label := programme.Item.Rating
		if label != "" && !seen[label] {
			seen[label] = true
			labels = append(labels, label)
		}
	}
	if err == nil {
		err = rows.Err()
	}
	rows.Close()
	if err != nil {
		return err
	}
	return writeCatchUpRatings(ctx, tx, labels)
}

func writeCatchUpRatings(ctx context.Context, tx *sql.Tx, labels []string) error {
	// Drive inserts in the same order for simultaneous guide imports.
	slices.Sort(labels)
	for batch := range slices.Chunk(slices.Compact(labels), 100) {
		values := make([]string, 0, len(batch))
		args := make([]any, 0, len(batch)*2)
		for _, label := range batch {
			values = append(values, "(?,?)")
			args = append(args, label, int(contentrating.EnforceLevelOf(label)))
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO livetv_catchup_ratings(label,level) VALUES "+strings.Join(values, ",")+" ON CONFLICT(label) DO NOTHING", args...); err != nil {
			return err
		}
	}
	return nil
}

package state

import (
	"context"
	"database/sql"

	"github.com/braedonsaunders/ether/internal/store"
)

func init() {
	store.RegisterViewerPurge("state", []string{"state_history_events"}, func(ctx context.Context, tx *sql.Tx, uid int64) error {
		_, err := tx.ExecContext(ctx, `DELETE FROM state_history_events WHERE user_id=?`, uid)
		return err
	})
	store.RegisterViewerPurge("state", []string{"state_lifetime_events"}, func(ctx context.Context, tx *sql.Tx, uid int64) error {
		_, err := tx.ExecContext(ctx, `DELETE FROM state_lifetime_events WHERE user_id=?`, uid)
		return err
	})
	store.RegisterViewerPurge("state", []string{"state_history_rank"}, func(ctx context.Context, tx *sql.Tx, uid int64) error {
		_, err := tx.ExecContext(ctx, `DELETE FROM state_history_rank WHERE user_id=?`, uid)
		return err
	})
	store.RegisterViewerMerge("state", []string{"state_history", "state_history_events", "state_lifetime_events", "state_history_rank"}, mergeViewerHistory)
}

func mergeViewerHistory(ctx context.Context, tx *sql.Tx, from, into int64) error {
	// Only imported history has the uniqueness constraint. Repeated ordinary
	// plays, even with identical timestamps, must remain separate.
	const duplicates = `SELECT src.id FROM state_history src
		WHERE src.user_id=? AND src.imported=1 AND EXISTS (
			SELECT 1 FROM state_history dst WHERE dst.user_id=? AND dst.imported=1
			AND dst.rating_key=src.rating_key AND dst.viewed_at=src.viewed_at)`
	rows, err := tx.QueryContext(ctx, `DELETE FROM state_lifetime_events WHERE history_id IN (`+duplicates+`) RETURNING rating_key`, from, into)
	if err != nil {
		return err
	}
	keys := make(map[int64]struct{})
	for rows.Next() {
		var key int64
		if err := rows.Scan(&key); err != nil {
			rows.Close()
			return err
		}
		keys[key] = struct{}{}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}

	// The history delete trigger adjusts removable history counts and dates.
	if _, err := tx.ExecContext(ctx, `DELETE FROM state_history WHERE id IN (`+duplicates+`)`, from, into); err != nil {
		return err
	}
	for key := range keys {
		for _, id := range []int64{from, 0} {
			query := `UPDATE state_history_rank SET (lifetime_views, last_lifetime)=
				(SELECT count(*),coalesce(max(viewed_at),0) FROM state_lifetime_events WHERE rating_key=?`
			args := []any{key}
			if id != 0 {
				query += ` AND user_id=?`
				args = append(args, id)
			}
			if _, err := tx.ExecContext(ctx, query+`) WHERE rating_key=? AND user_id=?`, append(args, key, id)...); err != nil {
				return err
			}
		}
	}
	for _, table := range []string{"state_history", "state_history_events", "state_lifetime_events"} {
		if _, err := tx.ExecContext(ctx, `UPDATE `+table+` SET user_id=? WHERE user_id=?`, into, from); err != nil {
			return err
		}
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO state_history_rank
		SELECT rating_key,?,kind,history_views,lifetime_views,last_history,last_lifetime FROM state_history_rank WHERE user_id=?
		ON CONFLICT(rating_key,user_id) DO UPDATE SET
		history_views=state_history_rank.history_views+excluded.history_views,
		lifetime_views=state_history_rank.lifetime_views+excluded.lifetime_views,
		last_history=CASE WHEN state_history_rank.last_history>excluded.last_history THEN state_history_rank.last_history ELSE excluded.last_history END,
		last_lifetime=CASE WHEN state_history_rank.last_lifetime>excluded.last_lifetime THEN state_history_rank.last_lifetime ELSE excluded.last_lifetime END`, into, from)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `DELETE FROM state_history_rank WHERE user_id=?`, from)
	return err
}

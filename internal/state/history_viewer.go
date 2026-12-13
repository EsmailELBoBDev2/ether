package state

import (
	"context"
	"database/sql"

	"github.com/braedonsaunders/ether/internal/store"
)

func init() {
	store.RegisterViewerTable("state", "state_history_events", "user_id", store.ViewerMergeUnion)
	store.RegisterViewerPurge("state", []string{"state_lifetime_events", "state_history_rank"}, purgeViewerLifetimeHistory)
	store.RegisterViewerMerge("state", []string{"state_lifetime_events"}, func(ctx context.Context, tx *sql.Tx, from, into int64) error {
		_, err := tx.ExecContext(ctx, `UPDATE state_lifetime_events SET user_id=? WHERE user_id=?`, into, from)
		return err
	})
	store.RegisterViewerMerge("state", []string{"state_history_rank"}, func(ctx context.Context, tx *sql.Tx, from, into int64) error {
		// Global rows already count both accounts; only per-account rows move.
		_, err := tx.ExecContext(ctx, `INSERT INTO state_history_rank SELECT rating_key,?,kind,history_views,lifetime_views,last_history,last_lifetime FROM state_history_rank WHERE user_id=? ON CONFLICT(rating_key,user_id) DO UPDATE SET history_views=state_history_rank.history_views+excluded.history_views,lifetime_views=state_history_rank.lifetime_views+excluded.lifetime_views,last_history=CASE WHEN state_history_rank.last_history>excluded.last_history THEN state_history_rank.last_history ELSE excluded.last_history END,last_lifetime=CASE WHEN state_history_rank.last_lifetime>excluded.last_lifetime THEN state_history_rank.last_lifetime ELSE excluded.last_lifetime END`, into, from)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `DELETE FROM state_history_rank WHERE user_id=?`, from)
		return err
	})
}

func purgeViewerLifetimeHistory(ctx context.Context, tx *sql.Tx, uid int64) error {
	// The viewer's rank rows identify the affected keys until the purge
	// finishes. Lock the global rows before counting survivors so concurrent
	// history inserts cannot overwrite the reconciliation or lose a play.
	const affected = ` WHERE user_id=0 AND rating_key IN (
		SELECT rating_key FROM state_history_rank WHERE user_id=? AND lifetime_views>0)`
	if _, err := tx.ExecContext(ctx, `UPDATE state_history_rank SET lifetime_views=lifetime_views`+affected, uid); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM state_lifetime_events WHERE user_id=?`, uid); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE state_history_rank AS rank
		SET (lifetime_views,last_lifetime) = (
			SELECT count(*),coalesce(max(viewed_at),0) FROM state_lifetime_events WHERE rating_key=rank.rating_key
		)`+affected, uid); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `DELETE FROM state_history_rank WHERE user_id=?`, uid)
	return err
}

package trakt

import (
	"context"
	"database/sql"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
)

func init() {
	store.RegisterAfter("trakt_title_match", "trakt")
	store.Register("trakt_title_match", 1, `
CREATE INDEX trakt_progress_title_match ON trakt_progress_item(rating_key) WHERE rating_key<>0;
`)
}

// InvalidateTitleBindings clears cached remote matches in the caller's title
// match transaction. The remote item keeps its provider identity and is
// resolved again during the next eligible Trakt check.
func InvalidateTitleBindings(ctx context.Context, tx *sql.Tx, ranges []core.TitleKeyRange) error {
	for _, r := range ranges {
		if r.Delta == 0 {
			continue
		}
		if _, err := tx.ExecContext(ctx, `UPDATE trakt_progress_cursor SET audit_pending=1
			WHERE (user_id,section) IN (SELECT user_id,section FROM trakt_progress_item
				WHERE rating_key<>0 AND rating_key BETWEEN ? AND ?)`, r.First, r.Last); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE trakt_progress_item SET rating_key=0,match_attempted=0
			WHERE rating_key<>0 AND rating_key BETWEEN ? AND ?`, r.First, r.Last); err != nil {
			return err
		}
	}
	return nil
}

package state

import (
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
)

func init() {
	store.RegisterAfter("state_completed_home_window", "state")
	store.Register("state_completed_home_window", 1, `CREATE INDEX state_history_completed_home_window
		ON state_history(user_id, viewed_at DESC, rating_key) WHERE completed=1;`)
}

// CompletedHomeWindow checks the raw event bound before the grouped Home
// review read. The probe walks only a prefix of this viewer's completed year.
func (s *State) CompletedHomeWindow(ctx context.Context, userID int64, from, to time.Time, limit int) (bool, error) {
	var tooMany bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM state_history
		WHERE user_id=? AND completed=1 AND viewed_at>=? AND viewed_at<?
		ORDER BY viewed_at DESC LIMIT 1 OFFSET ?)`, userID, from.UnixNano(), to.UnixNano(), limit).Scan(&tooMany)
	return !tooMany, err
}

// Walk the completed history index in display order. A point/range lookup
// by key finds a newer event within the same window. Using the row ID breaks
// ties between completions of the same title at the same time.
const completedBetweenQuery = `SELECT h.rating_key, h.viewed_at FROM state_history h`

// completedCountsQuery counts the distinct films and shows (an episode or
// season counts as its show) userID completed in the window, on the same
// covering index, answering one row.
var completedCountsQuery = `SELECT
 COUNT(DISTINCT CASE WHEN rating_key/1000000000000000=1 THEN rating_key END),
 COUNT(DISTINCT ` + store.CatalogShowKeySQL("rating_key", "a.show_key") + `)
 FROM state_history LEFT JOIN catalog_allocated_child a ON a.key=rating_key WHERE user_id=? AND completed=1 AND viewed_at>=? AND viewed_at<?`

// CompletedBetween lists the distinct keys of kinds (every kind when empty)
// userID completed in [from, to), most recently completed first, limit
// entries from offset (every entry when limit <= 0). Each entry carries the
// key and its latest completion in the window.
func (s *State) CompletedBetween(ctx context.Context, userID int64, from, to time.Time, kinds []core.KeyKind, offset, limit int) ([]core.HistoryEntry, error) {
	if userID <= 0 || !to.After(from) {
		return nil, nil
	}
	q := completedBetweenQuery
	sqlite := store.DialectOf(s.db) == store.SQLite
	if sqlite {
		q += " INDEXED BY state_history_completed_home_window"
	}
	q += ` WHERE h.user_id=? AND h.completed=1 AND h.viewed_at>=? AND h.viewed_at<?
 AND NOT EXISTS (SELECT 1 FROM state_history newer`
	if sqlite {
		q += " INDEXED BY state_history_continue_series"
	}
	q += ` WHERE newer.user_id=h.user_id AND newer.completed=1 AND newer.rating_key=h.rating_key
 AND newer.viewed_at<? AND (newer.viewed_at,newer.id)>(h.viewed_at,h.id))`
	args := []any{userID, from.UnixNano(), to.UnixNano(), to.UnixNano()}
	if len(kinds) > 0 {
		list := make([]string, len(kinds))
		for i, k := range kinds {
			list[i] = strconv.Itoa(int(k))
		}
		q += " AND " + store.RatingKeyKindSQL("h.rating_key") + " IN (" + strings.Join(list, ",") + ")"
	}
	q += " ORDER BY h.viewed_at DESC, h.rating_key"
	rows, err := s.queryWindow(ctx, q, args, offset, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []core.HistoryEntry
	for rows.Next() {
		var key, at int64
		if err := rows.Scan(&key, &at); err != nil {
			return nil, err
		}
		out = append(out, core.HistoryEntry{UserID: userID, Key: core.RatingKey(key), ViewedAt: time.Unix(0, at).UTC(), Completed: true})
	}
	return out, rows.Err()
}

// CompletedCounts reports how many distinct films and shows userID completed
// in [from, to), an episode or season counting as its show.
func (s *State) CompletedCounts(ctx context.Context, userID int64, from, to time.Time) (movies, shows int, err error) {
	if userID <= 0 || !to.After(from) {
		return 0, 0, nil
	}
	err = s.db.QueryRowContext(ctx, completedCountsQuery, userID, from.UnixNano(), to.UnixNano()).Scan(&movies, &shows)
	return movies, shows, err
}

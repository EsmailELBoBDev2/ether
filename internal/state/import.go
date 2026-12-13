package state

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
)

// ImportRecord uses native time units; source-specific parsing belongs to the
// importer. RatingsOnly preserves existing progress and completion counts.
type ImportRecord struct {
	UserID           int64
	Key              core.RatingKey
	Views            int
	Offset, Duration time.Duration
	Rating           float64
	ViewedAt         time.Time
	RatingsOnly      bool
}
type ImportBatch struct{ Records, History []ImportRecord }

// ImportTransaction commits a reviewed import with the caller's own bookkeeping
// and list writes. State owns every watch/history write and emits ordinary state
// events only after the complete transaction succeeds. Repeated history is inert.
func (s *State) ImportTransaction(ctx context.Context, prepare func(*sql.Tx) (ImportBatch, error)) error {
	_, err := s.ImportTransactionWithCount(ctx, prepare)
	return err
}

// ImportTransactionWithCount also reports how many Records added history or
// changed watch state. History-only entries are outside this count.
func (s *State) ImportTransactionWithCount(ctx context.Context, prepare func(*sql.Tx) (ImportBatch, error)) (int, error) {
	var result importResult
	err := func() error {
		if err := s.lockWrites(ctx); err != nil {
			return err
		}
		defer s.unlockWrites()
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		batch, err := prepare(tx)
		if err != nil {
			return err
		}
		result, err = s.importTx(ctx, tx, batch)
		if err != nil {
			return err
		}
		return tx.Commit()
	}()
	if err != nil {
		return 0, err
	}
	s.gen.Add(1)
	for _, ev := range result.events {
		ev.Imported = true
		s.emit(ev)
	}
	return result.changedRecords, nil
}

type importResult struct {
	events         []Event
	changedRecords int
}

func (s *State) importTx(ctx context.Context, tx *sql.Tx, b ImportBatch) (importResult, error) {
	now := s.now().UTC()
	var result importResult
	addHistory := func(r ImportRecord) error {
		at := int64(0)
		if !r.ViewedAt.IsZero() {
			at = r.ViewedAt.UnixNano()
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO state_history(user_id,rating_key,viewed_at,completed,imported) SELECT CAST(? AS BIGINT),CAST(? AS BIGINT),CAST(? AS BIGINT),1,1 WHERE NOT EXISTS(SELECT 1 FROM state_history WHERE user_id=? AND rating_key=? AND viewed_at=?) ON CONFLICT DO NOTHING`, r.UserID, r.Key, at, r.UserID, r.Key, at)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n > 0 {
			result.events = append(result.events, Event{Kind: EventScrobble, UserID: r.UserID, Key: r.Key, Completed: true, At: r.ViewedAt})
		}
		return nil
	}
	for _, r := range b.Records {
		if !r.Key.Valid() || r.UserID <= 0 || r.Views < 0 || r.Offset < 0 || r.Duration < 0 || r.Rating < 0 || r.Rating > 10 {
			return importResult{}, errors.New("invalid imported watch state")
		}
		before := len(result.events)
		if !r.RatingsOnly && r.Views > 0 {
			if err := addHistory(r); err != nil {
				return importResult{}, err
			}
		}
		if err := s.mergeImportRecord(ctx, tx, r, now, &result.events); err != nil {
			return importResult{}, err
		}
		if len(result.events) > before {
			result.changedRecords++
		}
	}
	type histAgg struct {
		userID int64
		key    core.RatingKey
		views  int
		latest int64
	}
	var histOrder [][2]int64
	histByIdent := map[[2]int64]*histAgg{}
	for _, r := range b.History {
		if !r.Key.Valid() || r.UserID <= 0 || r.ViewedAt.IsZero() {
			return importResult{}, errors.New("invalid imported history event")
		}
		if err := addHistory(r); err != nil {
			return importResult{}, err
		}
		ident := [2]int64{r.UserID, int64(r.Key)}
		agg := histByIdent[ident]
		if agg == nil {
			agg = &histAgg{userID: r.UserID, key: r.Key}
			histByIdent[ident] = agg
			histOrder = append(histOrder, ident)
		}
		agg.views++
		if v := r.ViewedAt.UnixNano(); v > agg.latest {
			agg.latest = v
		}
	}
	for _, ident := range histOrder {
		agg := histByIdent[ident]
		if _, err := tx.ExecContext(ctx, `INSERT INTO state_watch(user_id,rating_key,view_offset_ns,duration_ns,view_count,counted,last_viewed_at,user_rating,updated_at) VALUES(?,?,0,0,?,1,?,0,?) ON CONFLICT(user_id,rating_key) DO UPDATE SET counted=CASE WHEN state_watch.view_offset_ns=0 THEN 1 ELSE state_watch.counted END,view_count=CASE WHEN excluded.view_count>state_watch.view_count THEN excluded.view_count ELSE state_watch.view_count END,last_viewed_at=CASE WHEN excluded.last_viewed_at>state_watch.last_viewed_at THEN excluded.last_viewed_at ELSE state_watch.last_viewed_at END,updated_at=excluded.updated_at,version=state_watch.version+1`, agg.userID, agg.key, agg.views, agg.latest, now.UnixNano()); err != nil {
			return importResult{}, err
		}
	}
	return result, nil
}

func (s *State) mergeImportRecord(ctx context.Context, tx *sql.Tx, r ImportRecord, now time.Time, events *[]Event) error {
	cur, err := loadTx(ctx, tx, r.UserID, r.Key)
	if err != nil {
		return err
	}
	before := cur
	watchChanged := false
	if !r.RatingsOnly {
		// Imports without a source time can still restore state. A dated
		// snapshot can enrich a row with an equal source time.
		watchAt := cur.watchAt
		if watchAt.IsZero() {
			watchAt = cur.ws.LastViewedAt // includes rows restored from history alone
		}
		local := s.remoteWatchClock(r.UserID, r.Key, watchAt)
		if !r.ViewedAt.IsZero() && !local.Equal(r.ViewedAt) && remoteOlder(local, r.ViewedAt) {
			return nil
		}
		cur.ws.ViewOffset = r.Offset
		cur.mergeDuration(r.Duration)
		cur.ws.ViewCount = max(cur.ws.ViewCount, r.Views)
		cur.counted = r.Views > 0 && r.Offset == 0
		if r.ViewedAt.After(cur.ws.LastViewedAt) && r.ViewedAt.UnixNano() > 0 {
			cur.ws.LastViewedAt = r.ViewedAt.UTC()
		}
		at := r.ViewedAt.UTC()
		if at.IsZero() {
			at = now
		}
		if at.After(cur.watchAt) {
			cur.watchAt = at
		}
		watchChanged = cur.ws.ViewOffset != before.ws.ViewOffset ||
			cur.ws.Duration != before.ws.Duration || cur.ws.ViewCount != before.ws.ViewCount ||
			cur.counted != before.counted || !cur.ws.LastViewedAt.Equal(before.ws.LastViewedAt) ||
			!cur.watchAt.Equal(before.watchAt)
	}
	ratingChanged := (r.RatingsOnly || r.Rating > 0) && r.Rating != before.ws.UserRating
	if ratingChanged || r.RatingsOnly {
		cur.ws.UserRating = r.Rating
		if now.After(cur.ratingAt) {
			cur.ratingAt = now
		}
	}
	if !watchChanged && !ratingChanged && !r.RatingsOnly {
		return nil
	}
	cur.ws.UpdatedAt = now
	if err := saveTx(ctx, tx, r.UserID, cur); err != nil {
		return err
	}
	if watchChanged {
		*events = append(*events, Event{Kind: EventProgress, UserID: r.UserID, Key: r.Key, Offset: cur.ws.ViewOffset, Duration: cur.ws.Duration, State: "stopped", At: now})
	}
	if ratingChanged {
		*events = append(*events, Event{Kind: EventRated, UserID: r.UserID, Key: r.Key, Rating: r.Rating, At: now})
	}
	return nil
}

// ImportPlaylistTx preserves imported playlist IDs while enforcing ownership.
func ImportPlaylistTx(ctx context.Context, tx *sql.Tx, id, userID int64, title string, keys []core.RatingKey, at time.Time) (int64, error) {
	if userID <= 0 || title == "" {
		return 0, errors.New("invalid imported playlist")
	}
	now := at.UnixNano() // state_playlists stamps are unix nanoseconds
	if id != 0 {
		res, err := tx.ExecContext(ctx, `UPDATE state_playlists SET title=?,updated_at=? WHERE id=? AND user_id=?`, title, now, id, userID)
		if err != nil {
			return 0, err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return 0, err
		}
		if n == 0 {
			var exists bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM state_playlists WHERE id=?)`, id).Scan(&exists); err != nil {
				return 0, err
			}
			if exists {
				return 0, core.ErrNotFound
			}
			id = 0
		}
	}
	if id == 0 {
		if err := tx.QueryRowContext(ctx, `INSERT INTO state_playlists(user_id,title,updated_at) VALUES(?,?,?) RETURNING id`, userID, title, now).Scan(&id); err != nil {
			return 0, err
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM state_playlist_items WHERE playlist_id=?`, id); err != nil {
		return 0, err
	}
	for i, k := range keys {
		if !k.Valid() {
			return 0, fmt.Errorf("invalid playlist item %d", k)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO state_playlist_items(playlist_id,position,rating_key) VALUES(?,?,?)`, id, i, k); err != nil {
			return 0, err
		}
	}
	return id, nil
}

// ExportEntry is the state-owned, source-neutral view used by CSV exports.
type ExportEntry struct {
	Key    core.RatingKey
	Rating float64
	At     time.Time
}

func (s *State) ExportEntries(ctx context.Context, userID int64, ratings bool) ([]ExportEntry, error) {
	query := `SELECT h.rating_key,COALESCE(w.user_rating,0),h.viewed_at FROM state_history h LEFT JOIN state_watch w ON w.user_id=h.user_id AND w.rating_key=h.rating_key WHERE h.user_id=? AND h.completed=1 ORDER BY h.viewed_at`
	if ratings {
		query = `SELECT rating_key,user_rating,last_viewed_at FROM state_watch WHERE user_id=? AND user_rating>0`
	}
	rows, err := s.db.QueryContext(ctx, query, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ExportEntry{}
	for rows.Next() {
		var e ExportEntry
		var at int64
		if err := rows.Scan(&e.Key, &e.Rating, &at); err != nil {
			return nil, err
		}
		if at > 0 {
			e.At = time.Unix(0, at)
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// remoteWatchClock is the local watch clock an import must beat: the stored
// clock, or a newer watch action still waiting to be written. Imports run
// under the write lock without folding pending actions first.
func (s *State) remoteWatchClock(userID int64, key core.RatingKey, stored time.Time) time.Time {
	if s.pending != nil {
		if w, ok := s.pending.snapshot(userID, []core.RatingKey{key})[key]; ok && w.progress.at.After(stored) {
			return w.progress.at
		}
	}
	return stored
}

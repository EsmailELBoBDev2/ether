package state

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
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
	HasRating        bool
	RatedAt          time.Time
}
type ImportBatch struct{ Records, History []ImportRecord }

// ImportTransaction commits a reviewed import with the caller's own bookkeeping
// and list writes. State owns every watch/history write and emits ordinary state
// events only after the complete transaction succeeds. Repeated history is inert.
func (s *State) ImportTransaction(ctx context.Context, prepare func(*sql.Tx) (ImportBatch, error)) error {
	var events []Event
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
		events, err = s.importTx(ctx, tx, batch)
		if err != nil {
			return err
		}
		return tx.Commit()
	}()
	if err == nil {
		s.gen.Add(1)
		for _, ev := range events {
			ev.Imported = true
			s.emit(ev)
		}
	}
	return err
}

type titleImport struct {
	userID    int64
	key       core.RatingKey
	summary   *ImportRecord
	rating    *ImportRecord
	views     int
	plays     []time.Time
	seenPlays map[int64]bool
}

func (b *titleImport) addPlay(at time.Time) {
	if b.seenPlays == nil {
		b.seenPlays = make(map[int64]bool)
	}
	stamp := at.UnixNano()
	if !b.seenPlays[stamp] {
		b.seenPlays[stamp] = true
		b.plays = append(b.plays, at)
	}
}

func (s *State) importTx(ctx context.Context, tx *sql.Tx, b ImportBatch) ([]Event, error) {
	now := s.now()
	var events []Event
	var titles []*titleImport
	byTitle := map[[2]int64]*titleImport{}
	title := func(r ImportRecord) *titleImport {
		id := [2]int64{r.UserID, int64(r.Key)}
		if byTitle[id] == nil {
			entry := &titleImport{userID: r.UserID, key: r.Key}
			byTitle[id] = entry
			titles = append(titles, entry)
		}
		return byTitle[id]
	}
	for _, r := range b.Records {
		if !r.Key.Valid() || r.UserID <= 0 || r.Views < 0 || r.Offset < 0 || r.Duration < 0 || math.IsNaN(r.Rating) || r.Rating < 0 || r.Rating > 10 {
			return nil, errors.New("invalid imported watch state")
		}
		entry := title(r)
		if !r.RatingsOnly {
			entry.views = max(entry.views, r.Views)
			if entry.summary == nil || !r.ViewedAt.Before(entry.summary.ViewedAt) {
				summary := r
				entry.summary = &summary
			}
		}
		if r.HasRating || r.RatingsOnly || r.Rating > 0 {
			if r.RatedAt.IsZero() {
				r.RatedAt = r.ViewedAt
			}
			old := entry.rating
			// Prefer dated ratings. For equal dates (including missing dates),
			// keep the higher rating regardless of source row order.
			if old == nil || r.RatedAt.After(old.RatedAt) || (r.RatedAt.Equal(old.RatedAt) && r.Rating > old.Rating) {
				entry.rating = &r
			}
		}
	}
	for _, r := range b.History {
		if !r.Key.Valid() || r.UserID <= 0 || r.ViewedAt.IsZero() {
			return nil, errors.New("invalid imported history event")
		}
		title(r).addPlay(r.ViewedAt)
	}
	for _, entry := range titles {
		summary := entry.summary
		if len(entry.plays) == 0 && summary != nil && summary.Views > 0 && summary.Offset == 0 && !summary.ViewedAt.IsZero() {
			entry.addPlay(summary.ViewedAt)
		}
		var latest time.Time
		for _, at := range entry.plays {
			stamp := at.UnixNano()
			res, err := tx.ExecContext(ctx, `INSERT INTO state_history(user_id,rating_key,viewed_at,completed,imported)
SELECT CAST(? AS BIGINT),CAST(? AS BIGINT),CAST(? AS BIGINT),1,1
WHERE NOT EXISTS(SELECT 1 FROM state_history WHERE user_id=? AND rating_key=? AND viewed_at=? AND completed=1)
ON CONFLICT DO NOTHING`, entry.userID, entry.key, stamp, entry.userID, entry.key, stamp)
			if err != nil {
				return nil, err
			}
			n, err := res.RowsAffected()
			if err != nil {
				return nil, err
			}
			if n > 0 {
				events = append(events, Event{Kind: EventScrobble, UserID: entry.userID, Key: entry.key, Completed: true, At: at})
			}
			if at.After(latest) {
				latest = at
			}
		}
		if summary != nil || len(entry.plays) > 0 {
			views := max(entry.views, len(entry.plays))
			var offset, duration time.Duration
			var watchAt, viewed int64
			var progressChanged bool
			if summary != nil {
				offset, duration = summary.Offset, summary.Duration
				watchAt = now.UnixNano()
				if !summary.ViewedAt.IsZero() {
					watchAt = summary.ViewedAt.UnixNano()
				}
				var oldWatch int64
				if err := tx.QueryRowContext(ctx, `SELECT watch_at FROM state_watch WHERE user_id=? AND rating_key=?`, entry.userID, entry.key).Scan(&oldWatch); err != nil && !errors.Is(err, sql.ErrNoRows) {
					return nil, err
				}
				progressChanged = oldWatch == 0 || watchAt > oldWatch
			}
			// LastViewedAt also orders resume entries for existing clients.
			if summary != nil && summary.ViewedAt.After(latest) {
				latest = summary.ViewedAt
			}
			if !latest.IsZero() {
				viewed = latest.UnixNano()
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO state_watch(user_id,rating_key,view_offset_ns,duration_ns,view_count,counted,last_viewed_at,updated_at,watch_at)
VALUES(?,?,?,?,?,?,?,?,?)
ON CONFLICT(user_id,rating_key) DO UPDATE SET
view_offset_ns=CASE WHEN excluded.watch_at<>0 AND (state_watch.watch_at=0 OR excluded.watch_at>state_watch.watch_at) THEN excluded.view_offset_ns ELSE state_watch.view_offset_ns END,
duration_ns=CASE WHEN excluded.watch_at<>0 AND (state_watch.watch_at=0 OR excluded.watch_at>state_watch.watch_at) THEN excluded.duration_ns ELSE state_watch.duration_ns END,
counted=CASE WHEN excluded.watch_at<>0 AND (state_watch.watch_at=0 OR excluded.watch_at>state_watch.watch_at) THEN excluded.counted WHEN excluded.view_count>0 AND state_watch.view_offset_ns=0 THEN 1 ELSE state_watch.counted END,
view_count=CASE WHEN excluded.view_count>state_watch.view_count THEN excluded.view_count ELSE state_watch.view_count END,
last_viewed_at=CASE WHEN excluded.last_viewed_at<>0 AND (state_watch.last_viewed_at=0 OR excluded.last_viewed_at>state_watch.last_viewed_at) THEN excluded.last_viewed_at ELSE state_watch.last_viewed_at END,
updated_at=excluded.updated_at,
watch_at=CASE WHEN excluded.watch_at<>0 AND (state_watch.watch_at=0 OR excluded.watch_at>state_watch.watch_at) THEN excluded.watch_at ELSE state_watch.watch_at END,
version=state_watch.version+1`, entry.userID, entry.key, int64(offset), int64(duration), views, store.BoolInt(views > 0 && offset == 0), viewed, now.UnixNano(), watchAt); err != nil {
				return nil, err
			}
			if progressChanged {
				events = append(events, Event{Kind: EventProgress, UserID: entry.userID, Key: entry.key, Offset: offset, Duration: duration, State: "stopped", At: now})
			}
		}
		if r := entry.rating; r != nil {
			var old float64
			if err := tx.QueryRowContext(ctx, `SELECT user_rating FROM state_watch WHERE user_id=? AND rating_key=?`, entry.userID, entry.key).Scan(&old); err != nil && !errors.Is(err, sql.ErrNoRows) {
				return nil, err
			}
			rated := r.RatedAt
			if rated.IsZero() {
				rated = now
			}
			result, err := tx.ExecContext(ctx, `INSERT INTO state_watch(user_id,rating_key,user_rating,updated_at,rating_at)
VALUES(?,?,?,?,?)
ON CONFLICT(user_id,rating_key) DO UPDATE SET
user_rating=excluded.user_rating,updated_at=excluded.updated_at,rating_at=excluded.rating_at,version=state_watch.version+1
WHERE state_watch.rating_at=0 OR excluded.rating_at>state_watch.rating_at OR (excluded.rating_at=state_watch.rating_at AND excluded.user_rating>state_watch.user_rating)`, entry.userID, entry.key, r.Rating, now.UnixNano(), rated.UnixNano())
			if err != nil {
				return nil, err
			}
			n, err := result.RowsAffected()
			if err != nil {
				return nil, err
			}
			if n > 0 && r.Rating != old {
				events = append(events, Event{Kind: EventRated, UserID: entry.userID, Key: entry.key, Rating: r.Rating, At: rated})
			}
		}
	}
	return events, nil
}

// ImportPlaylistTx preserves imported playlist IDs while enforcing ownership.
func ImportPlaylistTx(ctx context.Context, tx *sql.Tx, id, userID int64, title string, keys []core.RatingKey, at time.Time) (int64, error) {
	if userID <= 0 || title == "" {
		return 0, errors.New("invalid imported playlist")
	}
	now := at.UnixNano() // state_playlists stamps are unix nanoseconds
	if id == 0 {
		if err := tx.QueryRowContext(ctx, `INSERT INTO state_playlists(user_id,title,updated_at) VALUES(?,?,?) RETURNING id`, userID, title, now).Scan(&id); err != nil {
			return 0, err
		}
	} else {
		res, err := tx.ExecContext(ctx, `UPDATE state_playlists SET title=?,updated_at=? WHERE id=? AND user_id=?`, title, now, id, userID)
		if err != nil {
			return 0, err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return 0, err
		}
		if n != 1 {
			return 0, core.ErrNotFound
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
	Key     core.RatingKey
	Rating  float64
	At      time.Time
	RatedAt time.Time
}

func (s *State) ExportEntries(ctx context.Context, userID int64, ratings bool) ([]ExportEntry, error) {
	query := `SELECT h.rating_key,COALESCE(w.user_rating,0),h.viewed_at,COALESCE(w.rating_at,0) FROM state_history h LEFT JOIN state_watch w ON w.user_id=h.user_id AND w.rating_key=h.rating_key WHERE h.user_id=? AND h.completed=1 ORDER BY h.viewed_at`
	if ratings {
		query = `SELECT rating_key,user_rating,rating_at,rating_at FROM state_watch WHERE user_id=? AND user_rating>0`
	}
	rows, err := s.db.QueryContext(ctx, query, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ExportEntry{}
	for rows.Next() {
		var e ExportEntry
		var at, ratedAt int64
		if err := rows.Scan(&e.Key, &e.Rating, &at, &ratedAt); err != nil {
			return nil, err
		}
		if at != 0 {
			e.At = time.Unix(0, at)
		}
		if ratedAt != 0 {
			e.RatedAt = time.Unix(0, ratedAt)
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

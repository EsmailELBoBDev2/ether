package identity

import (
	"context"
	"database/sql"
	"errors"
	"sync"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/frontend"
	"github.com/braedonsaunders/ether/internal/store"
)

func init() {
	store.RegisterAfter("identity_viewer_times", "auth")
	store.Register("identity_viewer_times", 1, `CREATE TABLE identity_viewer_times (
 viewer_id INTEGER PRIMARY KEY REFERENCES auth_users(id) ON DELETE CASCADE,
 last_login INTEGER NOT NULL DEFAULT 0,
 last_activity INTEGER NOT NULL DEFAULT 0
 );`)
}

const activityInterval = 5 * time.Minute

// ViewerTimes stores observed events, rather than inferring them from grants.
// Its activity throttle is local; the database update is monotonic across nodes.
type ViewerTimes struct {
	db         *sql.DB
	now        func() time.Time
	mu         sync.Mutex
	recent     map[int64]int64
	touches    *store.Outbox[int64, int64]
	background *backgroundWrites
}

func NewViewerTimes(db *sql.DB, now func() time.Time) (*ViewerTimes, error) {
	if db == nil {
		return nil, errors.New("identity: viewer times requires database")
	}
	if now == nil {
		now = time.Now
	}
	return &ViewerTimes{db: db, now: now, recent: make(map[int64]int64), background: backgroundFor(db)}, nil
}

func recordLogin(ctx context.Context, db interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}, viewerID, at int64) error {
	_, err := db.ExecContext(ctx, `INSERT INTO identity_viewer_times(viewer_id,last_login,last_activity) VALUES(?,?,?)
 ON CONFLICT(viewer_id) DO UPDATE SET
 last_login=CASE WHEN excluded.last_login>identity_viewer_times.last_login THEN excluded.last_login ELSE identity_viewer_times.last_login END,
 last_activity=CASE WHEN excluded.last_activity>identity_viewer_times.last_activity THEN excluded.last_activity ELSE identity_viewer_times.last_activity END`, viewerID, at, at)
	return err
}

// RecordOwnerLogin records a completed external owner sign-in after the
// external provider has authenticated it. Active owner status is rechecked.
func (s *ViewerTimes) RecordOwnerLogin(ctx context.Context, viewerID int64) error {
	if viewerID <= 0 {
		return core.ErrUnauthorized
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var owner int
	err = tx.QueryRowContext(ctx, `SELECT 1 FROM auth_users WHERE id=? AND active=1 AND is_owner=1`, viewerID).Scan(&owner)
	if errors.Is(err, sql.ErrNoRows) {
		return core.ErrUnauthorized
	}
	if err != nil {
		return err
	}
	if err = recordLogin(ctx, tx, viewerID, s.now().UnixMilli()); err != nil {
		return err
	}
	return tx.Commit()
}

// RecordSignIn notes a completed password or Quick Connect sign-in. Callers
// that must answer the client first invoke it after the response is written.
func (s *ViewerTimes) RecordSignIn(ctx context.Context, viewerID int64) error {
	if viewerID <= 0 {
		return core.ErrUnauthorized
	}
	// A single upsert is atomic. ExecContext releases the connection before
	// returning, while a cancelled sql.Tx can roll back asynchronously.
	return recordLogin(ctx, s.db, viewerID, s.now().UnixMilli())
}

// Observe queues authenticated activity at most once per viewer per node
// per interval. The write applies the same interval across nodes.
func (s *ViewerTimes) Observe(_ context.Context, viewerID int64) error {
	if viewerID <= 0 {
		return errors.New("identity: invalid viewer")
	}
	at := s.now().UnixMilli()
	if at <= 0 {
		return errors.New("identity: invalid observation time")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	previous := s.recent[viewerID]
	if previous > 0 && at-previous < activityInterval.Milliseconds() {
		return nil
	}
	if s.touches == nil {
		if s.background != nil {
			s.touches = s.background.activityTouches(s.db)
		} else {
			s.touches = newIdentityTouches("viewer activity", viewerActivityWriter(s.db))
		}
	}
	if s.touches != nil && s.touches.Enqueue(viewerID, at) {
		if len(s.recent) >= 4096 {
			clear(s.recent)
		}
		s.recent[viewerID] = at
	}
	return nil
}

func viewerActivityWriter(db *sql.DB) func(context.Context, int64, int64) error {
	return func(ctx context.Context, viewerID, at int64) error {
		_, err := db.ExecContext(ctx, `INSERT INTO identity_viewer_times(viewer_id,last_activity)
 SELECT id,? FROM auth_users WHERE id=?
 ON CONFLICT(viewer_id) DO UPDATE SET last_activity=excluded.last_activity
 WHERE excluded.last_activity>=identity_viewer_times.last_activity+?`, at, viewerID, activityInterval.Milliseconds())
		return err
	}
}

// Close drains observations before an independently owned database is closed.
func (s *ViewerTimes) Close(ctx context.Context) error {
	if s.background != nil {
		return nil // The database owner drains the shared activity queue.
	}
	s.mu.Lock()
	q := s.touches
	s.mu.Unlock()
	if q != nil {
		return q.Close(ctx)
	}
	return nil
}

// Get authorizes the active actor and active target using shared database
// state, so a stale node cannot assert owner access. Plex's durable last_seen
// records real authenticated events and can contribute to the activity time.
func (s *ViewerTimes) Get(ctx context.Context, actorID, viewerID int64) (frontend.ViewerTimes, error) {
	s.mu.Lock()
	q := s.touches
	s.mu.Unlock()
	if q == nil && s.background != nil {
		q = s.background.activityTouches(s.db)
	}
	var pending int64
	if q != nil {
		pending, _ = q.Pending(viewerID)
	}
	var login, activity, sourceSeen int64
	err := s.db.QueryRowContext(ctx, `SELECT COALESCE(t.last_login,0),COALESCE(t.last_activity,0),u.last_seen_at
 FROM auth_users u LEFT JOIN identity_viewer_times t ON t.viewer_id=u.id
 WHERE u.id=? AND u.active=1 AND EXISTS (SELECT 1 FROM auth_users a WHERE a.id=? AND a.active=1 AND (a.id=u.id OR a.is_owner=1))`, viewerID, actorID).Scan(&login, &activity, &sourceSeen)
	if errors.Is(err, sql.ErrNoRows) {
		return frontend.ViewerTimes{}, core.ErrUnauthorized
	}
	if err != nil {
		return frontend.ViewerTimes{}, err
	}
	if pending > 0 && (activity == 0 || pending >= activity+activityInterval.Milliseconds()) {
		activity = pending
	}
	if sourceSeen > 0 && sourceSeen <= (1<<63-1)/1000 && sourceSeen*1000 > activity {
		activity = sourceSeen * 1000
	}
	var result frontend.ViewerTimes
	if login > 0 {
		result.LastLogin = time.UnixMilli(login).UTC()
	}
	if activity > 0 {
		result.LastActivity = time.UnixMilli(activity).UTC()
	}
	return result, nil
}

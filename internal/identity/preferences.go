package identity

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/frontend"
	"github.com/braedonsaunders/ether/internal/store"
)

func NewPreferences(db *sql.DB, surface frontend.Protocol) *Preferences {
	return &Preferences{db: db, surface: surface}
}

func init() {
	store.RegisterAfter("frontend_preferences", "auth")
	store.Register("frontend_preferences", 1, `CREATE TABLE frontend_preferences (viewer_id INTEGER NOT NULL REFERENCES auth_users(id) ON DELETE CASCADE, surface TEXT NOT NULL, client TEXT NOT NULL, pref_key TEXT NOT NULL, value TEXT NOT NULL, PRIMARY KEY(viewer_id,surface,client,pref_key));`)
	store.Register("frontend_preferences", 2, `ALTER TABLE frontend_preferences ADD COLUMN revision INTEGER NOT NULL DEFAULT 0; ALTER TABLE frontend_preferences ADD COLUMN updated_at INTEGER NOT NULL DEFAULT 0;`)
}

const maxPreferenceBytes = 64 * 1024
const maxPreferencesPerViewer = 256

type Preferences struct {
	db      *sql.DB
	surface frontend.Protocol
}

func preferenceKeyOK(s string) bool {
	return s != "" && len(s) <= 128 && utf8.ValidString(s) && !strings.ContainsAny(s, "\x00\r\n")
}
func (s Preferences) valid(viewer *core.Viewer, client, key string) error {
	if s.db == nil || s.surface == "" || viewer == nil || viewer.ID <= 0 {
		return core.ErrUnauthorized
	}
	if !preferenceKeyOK(client) || !preferenceKeyOK(key) {
		return frontend.ErrInvalidPreferences
	}
	return nil
}
func (s Preferences) Get(ctx context.Context, viewer *core.Viewer, client, key string) (json.RawMessage, error) {
	if err := s.valid(viewer, client, key); err != nil {
		return nil, err
	}
	var raw string
	err := s.db.QueryRowContext(ctx, `SELECT p.value FROM frontend_preferences p JOIN auth_users u ON u.id=p.viewer_id WHERE p.viewer_id=? AND p.surface=? AND p.client=? AND p.pref_key=? AND u.active=1`, viewer.ID, string(s.surface), client, key).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, frontend.ErrPreferencesNotFound
	}
	if err != nil {
		return nil, err
	}
	return json.RawMessage(raw), nil
}
func (s Preferences) Put(ctx context.Context, viewer *core.Viewer, client, key string, raw json.RawMessage) error {
	if err := s.valid(viewer, client, key); err != nil {
		return err
	}
	if len(raw) > maxPreferenceBytes {
		return frontend.ErrPreferencesLimit
	}
	if !json.Valid(raw) {
		return frontend.ErrInvalidPreferences
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// Serializes quota checks for a viewer on SQLite and PostgreSQL.
	lock, err := tx.ExecContext(ctx, `UPDATE auth_users SET id=id WHERE id=? AND active=1`, viewer.ID)
	if err != nil {
		return err
	}
	n, err := lock.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return core.ErrUnauthorized
	}
	var exists, count int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM frontend_preferences WHERE viewer_id=? AND surface=? AND client=? AND pref_key=?`, viewer.ID, string(s.surface), client, key).Scan(&exists); err != nil {
		return err
	}
	if exists == 0 {
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM frontend_preferences WHERE viewer_id=?`, viewer.ID).Scan(&count); err != nil {
			return err
		}
		if count >= maxPreferencesPerViewer {
			return frontend.ErrPreferencesLimit
		}
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO frontend_preferences(viewer_id,surface,client,pref_key,value) VALUES(?,?,?,?,?) ON CONFLICT(viewer_id,surface,client,pref_key) DO UPDATE SET value=excluded.value`, viewer.ID, string(s.surface), client, key, string(raw)); err != nil {
		return err
	}
	return tx.Commit()
}
func (s Preferences) Delete(ctx context.Context, viewer *core.Viewer, client, key string) error {
	if err := s.valid(viewer, client, key); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `DELETE FROM frontend_preferences WHERE viewer_id=? AND surface=? AND client=? AND pref_key=? AND EXISTS (SELECT 1 FROM auth_users WHERE id=? AND active=1)`, viewer.ID, string(s.surface), client, key, viewer.ID)
	return err
}

func (s Preferences) GetVersioned(ctx context.Context, viewer *core.Viewer, client, key string) (json.RawMessage, int64, time.Time, error) {
	return s.getVersioned(ctx, s.db, viewer, client, key)
}

func (s Preferences) getVersioned(ctx context.Context, db store.Querier, viewer *core.Viewer, client, key string) (json.RawMessage, int64, time.Time, error) {
	if err := s.valid(viewer, client, key); err != nil {
		return nil, 0, time.Time{}, err
	}
	var raw string
	var rev, updated int64
	err := db.QueryRowContext(ctx, `SELECT p.value,p.revision,p.updated_at FROM frontend_preferences p JOIN auth_users u ON u.id=p.viewer_id WHERE p.viewer_id=? AND p.surface=? AND p.client=? AND p.pref_key=? AND u.active=1`, viewer.ID, string(s.surface), client, key).Scan(&raw, &rev, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, 0, time.Time{}, frontend.ErrPreferencesNotFound
	}
	if err != nil {
		return nil, 0, time.Time{}, err
	}
	return json.RawMessage(raw), rev, time.UnixMilli(updated).UTC(), nil
}

func (s Preferences) PutVersioned(ctx context.Context, viewer *core.Viewer, client, key string, raw json.RawMessage) (rev int64, updated time.Time, err error) {
	err = s.TransactPreferences(ctx, viewer, func(_ *sql.Tx, records frontend.PreferenceRecords) error {
		var e error
		rev, updated, e = records.PutVersioned(ctx, viewer, client, key, raw)
		return e
	})
	if err != nil {
		return 0, time.Time{}, err
	}
	return rev, updated, nil
}

type preferenceTx struct {
	Preferences
	tx       *sql.Tx
	viewerID int64
}

func (s Preferences) TransactPreferences(ctx context.Context, viewer *core.Viewer, write func(*sql.Tx, frontend.PreferenceRecords) error) error {
	if s.db == nil || viewer == nil || viewer.ID <= 0 {
		return core.ErrUnauthorized
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	lock, err := tx.ExecContext(ctx, `UPDATE auth_users SET id=id WHERE id=? AND active=1`, viewer.ID)
	if err != nil {
		return err
	}
	n, err := lock.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return core.ErrUnauthorized
	}
	if err := write(tx, preferenceTx{Preferences: s, tx: tx, viewerID: viewer.ID}); err != nil {
		return err
	}
	return tx.Commit()
}

func (s preferenceTx) valid(viewer *core.Viewer, client, key string) error {
	if viewer == nil || viewer.ID != s.viewerID {
		return core.ErrUnauthorized
	}
	return s.Preferences.valid(viewer, client, key)
}

func (s preferenceTx) GetVersioned(ctx context.Context, viewer *core.Viewer, client, key string) (json.RawMessage, int64, time.Time, error) {
	if err := s.valid(viewer, client, key); err != nil {
		return nil, 0, time.Time{}, err
	}
	return s.getVersioned(ctx, s.tx, viewer, client, key)
}

func (s preferenceTx) Delete(ctx context.Context, viewer *core.Viewer, client, key string) error {
	if err := s.valid(viewer, client, key); err != nil {
		return err
	}
	_, err := s.tx.ExecContext(ctx, `DELETE FROM frontend_preferences WHERE viewer_id=? AND surface=? AND client=? AND pref_key=?`, viewer.ID, string(s.surface), client, key)
	return err
}

func (s preferenceTx) PutVersioned(ctx context.Context, viewer *core.Viewer, client, key string, raw json.RawMessage) (int64, time.Time, error) {
	if err := s.valid(viewer, client, key); err != nil {
		return 0, time.Time{}, err
	}
	if len(raw) > maxPreferenceBytes {
		return 0, time.Time{}, frontend.ErrPreferencesLimit
	}
	if !json.Valid(raw) {
		return 0, time.Time{}, frontend.ErrInvalidPreferences
	}
	var exists, count int
	if err := s.tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM frontend_preferences WHERE viewer_id=? AND surface=? AND client=? AND pref_key=?`, viewer.ID, string(s.surface), client, key).Scan(&exists); err != nil {
		return 0, time.Time{}, err
	}
	if exists == 0 {
		if err := s.tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM frontend_preferences WHERE viewer_id=?`, viewer.ID).Scan(&count); err != nil {
			return 0, time.Time{}, err
		}
		if count >= maxPreferencesPerViewer {
			return 0, time.Time{}, frontend.ErrPreferencesLimit
		}
	}
	now := time.Now().UTC().Truncate(time.Millisecond)
	var rev int64
	err := s.tx.QueryRowContext(ctx, `INSERT INTO frontend_preferences(viewer_id,surface,client,pref_key,value,revision,updated_at) VALUES(?,?,?,?,?,1,?) ON CONFLICT(viewer_id,surface,client,pref_key) DO UPDATE SET value=excluded.value,revision=frontend_preferences.revision+1,updated_at=excluded.updated_at RETURNING revision`, viewer.ID, string(s.surface), client, key, string(raw), now.UnixMilli()).Scan(&rev)
	if err != nil {
		return 0, time.Time{}, err
	}
	return rev, now, nil
}

var _ frontend.Preferences = Preferences{}

package playback

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
)

type resumeExecer interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}
type nzbLease struct {
	hash          string
	owner         payloadOwner
	commitUnknown atomic.Bool
}

var errResumeCommitUnknown = errors.New("playback: resume commit outcome unknown")

func (s *resumeStore) writeBundle(ctx context.Context, rec resumeRecord, lease *nzbLease, points []core.KeyframePoint, probe core.MediaInfo, nzb []byte) (bool, error) {
	if lease == nil || lease.owner.state == nil {
		return false, core.ErrNotAvailable
	}
	lease.owner.state.mu.Lock()
	defer lease.owner.state.mu.Unlock()
	if lease.owner.state.released {
		return false, core.ErrNotAvailable
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	if err := payloadLock(ctx, s.db, tx, s.payload.domain, lease.hash); err != nil {
		return false, err
	}
	if err := s.lockResume(ctx, tx, rec); err != nil {
		return false, err
	}
	// A replay after verified incarnation recovery cannot recreate a reference
	// to a file whose writer responsibility has already been retired.
	var owner int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM playback_payload_owners WHERE namespace=? AND digest=? AND domain=? AND incarnation=? AND payload_hash=?`, payloadNamespace, lease.owner.header.Digest, lease.owner.domain, lease.owner.incarnation, lease.hash).Scan(&owner); err != nil {
		return false, err
	}
	if owner != 1 {
		return false, core.ErrNotAvailable
	}
	current, err := resumeOrderTx(ctx, tx, rec)
	if err != nil {
		return false, err
	}
	if !rec.supersedes(lease.hash, current) {
		return false, nil
	}
	if err := saveResumeRowTx(ctx, tx, rec, lease.hash); err != nil {
		return false, err
	}
	if err := saveIndexWith(ctx, tx, rec.userID, rec.key, rec.release.ID, points, probe.KeyframesSource); err != nil {
		return false, err
	}
	if err := saveProbeWith(ctx, tx, rec.userID, rec.key, rec.release.ID, nzb, probe, rec.updatedAt, openedViewerProbe(rec.release, nzb, probe.Size)); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		lease.commitUnknown.Store(true)
		return false, fmt.Errorf("%w: %w", errResumeCommitUnknown, err)
	}
	if current.hash != "" && current.hash != lease.hash {
		s.gcNZB(ctx, current.hash)
	}
	return true, nil
}

func (s *resumeStore) lockResume(ctx context.Context, tx *sql.Tx, rec resumeRecord) error {
	return store.LockKey(ctx, store.DialectOf(s.db), tx, fmt.Sprintf("playback:resume:%d:%d", rec.userID, rec.key))
}

func resumeOrderTx(ctx context.Context, tx *sql.Tx, rec resumeRecord) (resumeOrder, error) {
	var current resumeOrder
	var updatedAt int64
	err := tx.QueryRowContext(ctx, `SELECT nzb_hash, release_id, selection_version, updated_at
FROM playback_resume WHERE user_id=? AND rating_key=?`, rec.userID, int64(rec.key)).
		Scan(&current.hash, &current.release, &current.version, &updatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return resumeOrder{}, nil
	}
	if current.version == 0 {
		current.version = time.UnixMilli(updatedAt).UnixNano()
	}
	return current, err
}

// Advance the durable selection even when the payload and its probe are
// already stored. Otherwise an older, different choice could still replace it.
func (s *resumeStore) advanceCurrentSelection(ctx context.Context, rec resumeRecord, hash string, observed resumeOrder) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	if err := s.lockResume(ctx, tx, rec); err != nil {
		return false, err
	}
	current, err := resumeOrderTx(ctx, tx, rec)
	if err != nil {
		return false, err
	}
	if current != observed || !rec.supersedes(hash, current) {
		return false, nil
	}
	if current.version == rec.order(hash).version {
		return true, nil
	}
	_, err = tx.ExecContext(ctx, `UPDATE playback_resume SET selection_version=?, updated_at=?
WHERE user_id=? AND rating_key=?`, rec.order(hash).version, rec.updatedAt.UnixMilli(), rec.userID, int64(rec.key))
	if err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}

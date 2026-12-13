package playback

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/reqmemo"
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
	if err := s.reconcileBundleFile(ctx, tx, rec, lease.hash, nzb, current); err != nil {
		return false, err
	}
	if err := saveResumeRowTx(ctx, tx, rec, lease.hash); err != nil {
		return false, err
	}
	scope := rec.release.SelectedFileScope()
	if len(points) == 0 {
		// Index discovery may finish while the first selection is being
		// committed, before it has a durable row to attach to directly.
		if live := s.liveProbeHash(rec.userID, rec.key, rec.release.ID, lease.hash); live != nil &&
			live.fileScope == encodeFileScope(scope) && live.info.Size == rec.size && len(live.points) > 0 {
			points = keyframesOf(live.points)
			probe.KeyframesSource = live.pointsSource
		}
	}
	if err := saveIndexWith(ctx, tx, rec.userID, rec.key, rec.release.ID, points, probe.KeyframesSource, indexBinding(lease.hash, scope)); err != nil {
		return false, err
	}
	if err := saveProbeWith(ctx, tx, rec.userID, rec.key, rec.release.ID, nzb, probe, rec.updatedAt, scope); err != nil {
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

// reconcileBundleFile runs under the resume lock, before the selected row is
// replaced. Other release IDs can keep their bounded picker facts.
func (s *resumeStore) reconcileBundleFile(ctx context.Context, tx *sql.Tx, rec resumeRecord, hash string, nzb []byte, current resumeOrder) error {
	reqmemo.ForgetPrefix(ctx, resumeMemoKey(rec.userID, rec.key)+":probe:")
	scope := rec.release.SelectedFileScope()
	identity := torrentProbeIdentity(nzb)
	sameFile := false
	if current.release == rec.release.ID && current.hash != "" {
		var raw string
		var size int64
		if err := tx.QueryRowContext(ctx, `SELECT release_json, size FROM playback_resume WHERE user_id=? AND rating_key=?`, rec.userID, int64(rec.key)).Scan(&raw, &size); err != nil {
			return err
		}
		var old core.Release
		if json.Unmarshal([]byte(raw), &old) == nil && old.SelectedFileScope() == scope && compatibleFileSize(size, rec.size) {
			sameFile = current.hash == hash
			if !sameFile && identity != "" {
				if previous, err := s.readNZB(current.hash); err == nil {
					sameFile = torrentProbeIdentity(previous) == identity
				}
			}
		}
	}
	if sameFile {
		if _, err := tx.ExecContext(ctx, `UPDATE playback_index SET file_binding=? WHERE user_id=? AND rating_key=? AND release_id=? AND file_binding=?`,
			indexBinding(hash, scope), rec.userID, int64(rec.key), rec.release.ID, indexBinding(current.hash, scope)); err != nil {
			return err
		}
	} else if _, err := tx.ExecContext(ctx, `DELETE FROM playback_index WHERE user_id=? AND rating_key=? AND release_id=?`, rec.userID, int64(rec.key), rec.release.ID); err != nil {
		return err
	}
	// A prior probe for this release may still exist after playing another
	// version. Keep it only when its own descriptor and selector verify it.
	selector := encodeFileScope(scope)
	if current.release == rec.release.ID && !sameFile {
		_, err := tx.ExecContext(ctx, `DELETE FROM playback_probe WHERE user_id=? AND rating_key=? AND release_id=?`, rec.userID, int64(rec.key), rec.release.ID)
		return err
	}
	_, err := tx.ExecContext(ctx, `DELETE FROM playback_probe WHERE user_id=? AND rating_key=? AND release_id=?
AND ((file_scope<>? AND (file_scope<>'' OR ?=FALSE))
     OR (nzb_hash<>? AND (file_identity<>? OR ?=''))
     OR (? > 0 AND size<>?))`, rec.userID, int64(rec.key), rec.release.ID, selector, sameFile, hash, identity, identity, rec.size, rec.size)
	if err != nil || identity == "" {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE playback_probe SET nzb_hash=?, file_scope=? WHERE user_id=? AND rating_key=? AND release_id=? AND file_identity=? AND nzb_hash<>?`,
		hash, selector, rec.userID, int64(rec.key), rec.release.ID, identity, hash)
	return err
}

func compatibleFileSize(a, b int64) bool {
	return a <= 0 || b <= 0 || a == b
}

func encodeFileScope(scope core.SelectedFileScope) string {
	b, _ := json.Marshal(scope)
	return string(b)
}

func indexBinding(hash string, scope core.SelectedFileScope) string {
	return nzbHash([]byte(hash + encodeFileScope(scope)))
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

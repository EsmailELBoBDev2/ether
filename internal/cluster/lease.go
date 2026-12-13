package cluster

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/braedonsaunders/ether/internal/store"
)

// DefaultUpdateLeaseTTL bounds how long a node may hold the update lease
// without renewing it: long enough to drain, install, restart and confirm
// a release, short enough that a node that died mid-update does not block
// the rest of the cluster for long.
const DefaultUpdateLeaseTTL = 20 * time.Minute

// ErrVersionFailed is returned by UpdateLease.Acquire for a release that
// was rolled back on some node of the cluster; the other nodes skip it.
var ErrVersionFailed = errors.New("cluster: this release was rolled back on another node")

// UpdateLease serialises self-updates across a cluster: a node installs a
// release only while it holds the lease, so nodes restart one at a time.
// The lease is one row (cluster_update_lease) taken with a conditional
// upsert — free, expired or already ours — and renewed by the holder while
// it drains, installs, restarts and confirms the new version. Times are
// Unix milliseconds from the caller's clock (see Postgres for the clock
// policy).
type UpdateLease struct {
	DB     *sql.DB
	NodeID string
	// TTL is the lease lifetime from each acquisition or renewal
	// (DefaultUpdateLeaseTTL).
	TTL time.Duration
	Now func() time.Time
}

// LeaseHolder describes the current lease.
type LeaseHolder struct {
	NodeID     string    `json:"nodeId"`
	Version    string    `json:"version"`
	AcquiredAt time.Time `json:"acquiredAt"`
	ExpiresAt  time.Time `json:"expiresAt"`
}

func (l *UpdateLease) now() time.Time {
	if l.Now == nil {
		return time.Now()
	}
	return l.Now()
}

func (l *UpdateLease) ttl() time.Duration {
	if l.TTL <= 0 {
		return DefaultUpdateLeaseTTL
	}
	return l.TTL
}

// Acquire takes the lease for installing version, or renews it when this
// node already holds it. It reports false while another node holds an
// unexpired lease, and ErrVersionFailed when version rolled back on some
// node.
func (l *UpdateLease) Acquire(ctx context.Context, version string) (bool, error) {
	tx, done, err := store.BeginJoinedTx(ctx, l.DB)
	if err != nil {
		return false, err
	}
	defer done()

	now := l.now()
	nowMS, exp := now.UnixMilli(), now.Add(l.ttl()).UnixMilli()
	// Acquire the singleton row before reading the failure history.
	// ReportFailed locks the same row before changing the history.
	res, err := tx.ExecContext(ctx, `INSERT INTO cluster_update_lease(id, node_id, version, acquired_at, expires_at)
VALUES (1, ?, ?, ?, ?)
ON CONFLICT(id) DO UPDATE SET
	acquired_at = CASE WHEN cluster_update_lease.node_id = excluded.node_id
		AND cluster_update_lease.version = excluded.version
		AND cluster_update_lease.expires_at >= excluded.acquired_at
		THEN cluster_update_lease.acquired_at ELSE excluded.acquired_at END,
	node_id = excluded.node_id, version = excluded.version, expires_at = excluded.expires_at
WHERE cluster_update_lease.node_id = excluded.node_id OR cluster_update_lease.node_id = ''
	OR cluster_update_lease.expires_at < excluded.acquired_at`, l.NodeID, version, nowMS, exp)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	var failed bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM cluster_failed_updates WHERE version=?)
	OR EXISTS(SELECT 1 FROM cluster_update_lease WHERE id=1 AND failed_version <> '' AND failed_version=?)`,
		version, version).Scan(&failed); err != nil {
		return false, err
	}
	if failed {
		return false, ErrVersionFailed
	}
	if n == 0 {
		return false, nil
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}

// Release gives the lease back if this node holds it.
func (l *UpdateLease) Release(ctx context.Context) error {
	_, err := l.DB.ExecContext(ctx, `UPDATE cluster_update_lease SET node_id='', expires_at=0 WHERE id=1 AND node_id=?`, l.NodeID)
	return err
}

// ReportFailed bars this version from future automatic updates and releases
// the reporter's lease. Failed versions never expire. A corrected build
// must use a new version.
func (l *UpdateLease) ReportFailed(ctx context.Context, version string) error {
	tx, done, err := store.BeginJoinedTx(ctx, l.DB)
	if err != nil {
		return err
	}
	defer done()

	if _, err := tx.ExecContext(ctx, `INSERT INTO cluster_update_lease(id) VALUES (1)
ON CONFLICT(id) DO UPDATE SET id=excluded.id`); err != nil {
		return err
	}
	// Save the legacy value as well in case an older node reported it
	// after the migration. Keep that field current for older readers.
	if _, err := tx.ExecContext(ctx, `INSERT INTO cluster_failed_updates(version)
SELECT failed_version FROM cluster_update_lease WHERE id=1 AND failed_version <> ''
UNION SELECT CAST(? AS TEXT)
ON CONFLICT(version) DO NOTHING`, version); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE cluster_update_lease SET failed_version=?,
	node_id = CASE WHEN node_id = ? THEN '' ELSE node_id END,
	expires_at = CASE WHEN node_id = ? THEN 0 ELSE expires_at END
WHERE id=1`, version, l.NodeID, l.NodeID); err != nil {
		return err
	}
	return tx.Commit()
}

// Holder returns the current unexpired lease, or nil when the lease is
// free.
func (l *UpdateLease) Holder(ctx context.Context) (*LeaseHolder, error) {
	var h LeaseHolder
	var acq, exp int64
	err := l.DB.QueryRowContext(ctx, `SELECT node_id, version, acquired_at, expires_at FROM cluster_update_lease WHERE id=1`).
		Scan(&h.NodeID, &h.Version, &acq, &exp)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if h.NodeID == "" || exp < l.now().UnixMilli() {
		return nil, nil
	}
	h.AcquiredAt, h.ExpiresAt = time.UnixMilli(acq), time.UnixMilli(exp)
	return &h, nil
}

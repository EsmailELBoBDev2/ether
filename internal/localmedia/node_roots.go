package localmedia

import (
	"context"

	"github.com/braedonsaunders/ether/internal/store"
)

// RootNodeJoinSQL joins observations to local_roots (aliased r) by primary
// key. The query binds the current node ID, or an empty string on standalone.
const RootNodeJoinSQL = ` LEFT JOIN local_node_roots nr
	ON nr.root_id=r.id AND nr.node_id=? AND nr.path=r.path`

// RootOnlineSQL uses pre-upgrade state until this node reports on the mount.
const RootOnlineSQL = `COALESCE(nr.online, r.online)`

func (s *Service) applyNodeRootStatus(ctx context.Context, id int64, path string, st RootStatus, start bool) error {
	now := s.now().Unix()
	var started int64
	if start && st.Online {
		started = now
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	// Retain the shared device check when another node starts scanning.
	// Capture the first observed device atomically with the node status.
	if st.Online && st.Device != "" {
		res, err := tx.ExecContext(ctx, `UPDATE local_roots SET device_id=?
			WHERE id=? AND path=? AND (device_id='' OR device_id=?)`, st.Device, id, path, st.Device)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrRootOffline
		}
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO local_node_roots
		(root_id, node_id, path, online, offline_reason, network,
		 dir_times_unreliable, scan_interrupted, last_scan_started)
		SELECT id, ?, path, ?, ?,
			CASE WHEN ?<>0 THEN ? ELSE network END,
			CASE WHEN ?<>0 THEN 1 ELSE dir_times_unreliable END, ?, ?
		FROM local_roots WHERE id=? AND path=?`+store.ForUpdate(store.DialectOf(s.db))+`
		ON CONFLICT(root_id, node_id) DO UPDATE SET
			path=excluded.path, online=excluded.online, offline_reason=excluded.offline_reason,
			network=CASE WHEN local_node_roots.path<>excluded.path OR excluded.online<>0
				THEN excluded.network ELSE local_node_roots.network END,
			dir_times_unreliable=CASE WHEN local_node_roots.path<>excluded.path OR excluded.dir_times_unreliable<>0
				THEN excluded.dir_times_unreliable ELSE local_node_roots.dir_times_unreliable END,
			scan_interrupted=CASE WHEN excluded.online=0 THEN 1
				WHEN excluded.last_scan_started<>0 THEN 0 ELSE local_node_roots.scan_interrupted END,
			last_scan_started=CASE WHEN local_node_roots.path<>excluded.path OR excluded.last_scan_started<>0
				THEN excluded.last_scan_started ELSE local_node_roots.last_scan_started END,
			last_scan_finished=CASE WHEN local_node_roots.path<>excluded.path
				THEN 0 ELSE local_node_roots.last_scan_finished END`,
		s.nodeID, b2i(st.Online), st.Reason, b2i(st.Online), b2i(st.Network),
		b2i(st.DirTimesUnreliable), b2i(!st.Online), started, id, path)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return tx.Commit()
}

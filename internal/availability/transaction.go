package availability

import (
	"context"
	"database/sql"
)

// beginTx holds a connection until rollback has returned it to the pool.
// On cancellation database/sql can start rolling back on its own goroutine.
// Tx.Rollback may then return ErrTxDone while that rollback is still running.
// Closing the pinned connection joins it before the availability worker exits.
func (s *Service) beginTx(ctx context.Context) (*sql.Tx, func(), error) {
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return nil, nil, err
	}
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		conn.Close()
		return nil, nil, err
	}
	return tx, func() {
		_ = tx.Rollback()
		_ = conn.Close()
	}, nil
}

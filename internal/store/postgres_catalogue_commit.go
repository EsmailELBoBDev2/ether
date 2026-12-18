package store

import (
	"context"
	"database/sql"
	"sync"
	"sync/atomic"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

var postgresCatalogueCommitObservers sync.Map // primary *sql.DB -> *postgresCatalogueCommitObserver

type postgresCatalogueCommitObserver struct {
	onCommit atomic.Pointer[func()]
}

// FollowPostgresCatalogueCommits calls wake after this node commits a
// transaction that queued a catalogue or policy marker. Wake must not block or use
// the writer's connection.
func FollowPostgresCatalogueCommits(db *sql.DB, wake func()) func() {
	observer, ok := postgresCatalogueCommitObservers.Load(db)
	if !ok {
		return func() {}
	}
	o := observer.(*postgresCatalogueCommitObserver)
	o.onCommit.Store(&wake)
	return func() { o.onCommit.CompareAndSwap(&wake, nil) }
}

func (o *postgresCatalogueCommitObserver) configure(_ context.Context, cfg *pgx.ConnConfig) error {
	t := &postgresCatalogueCommitTrace{observer: o}
	cfg.Tracer = t
	cfg.OnNotice = func(_ *pgconn.PgConn, n *pgconn.Notice) {
		if n.Code == "ET042" && (n.Message == "Ether catalogue commit pending" || n.Message == "Ether viewer policy commit pending") {
			t.pending = true
		}
	}
	return nil
}

type postgresCatalogueCommitTrace struct {
	observer *postgresCatalogueCommitObserver
	pending  bool // used only by this pgx connection
}

func (t *postgresCatalogueCommitTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return ctx
}

func (t *postgresCatalogueCommitTrace) TraceQueryEnd(_ context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	// pgx has read ReadyForQuery here, including when an autocommit
	// statement returns rows. A notice inside an open transaction only
	// arms the callback. Rollback discards its marker.
	if !t.pending || conn.PgConn().TxStatus() != 'I' {
		return
	}
	t.pending = false
	if data.Err == nil && data.CommandTag.String() != "ROLLBACK" {
		if wake := t.observer.onCommit.Load(); wake != nil {
			(*wake)()
		}
	}
}

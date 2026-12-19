package store

import (
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"
)

// SQLiteCommitWork is maintenance that triggers only queue while a
// statement runs, and that the store performs for the whole write before
// it commits.
//
// SQLite compiles into a statement the program of every trigger the
// statement can fire, and of every trigger those can fire in turn, whether
// or not a row ever fires them. Maintenance written as a trigger on a hot
// table is therefore prepared again with every statement that can reach
// it. The stored search index and the series rating copies put 300 KiB into
// each title write that way, and the write's statements no longer fitted a
// connection's statement cache together: every title re-prepared them. A
// trigger that only queues a key costs a few hundred bytes, and the queued
// work runs as its own statements, once per transaction and one set of
// rows at a time.
//
// The work runs inside the transaction that queued it, immediately before
// the commit, so no other connection reads the written rows without their
// maintenance. A statement outside a transaction runs in a savepoint with
// its work. Work that fails rolls the write back.
//
// The work's statements are the write's own. Each is recorded in the
// caller's query statistics under its own text, with its rows, its time and
// its read or write count, so a request's statement count, its writes and
// the plans a guardrail checks include what the write cost at commit. A
// tool that plans a request's statements on a connection of its own opens
// that connection with OpenSQLitePlanReader, which gives it the work's
// TEMP tables.
type SQLiteCommitWork struct {
	// Name identifies the work in errors and logs.
	Name string
	// Setup installs the connection-local state the work needs (a TEMP
	// table that takes this connection's queued keys, and the triggers
	// that fill it). It reports false while the schema does not exist.
	Setup SQLiteSessionSetup
	// Tables are the tables a statement must name to queue work, directly
	// or through their triggers. A statement outside a transaction that
	// names none of them runs exactly as it did before.
	Tables []string
	// Pending is a query of one row holding one boolean: whether this
	// connection has queued work. It runs before every commit, so it must
	// read nothing but the connection's own queue.
	Pending string
	// Run performs the queued work and empties the queue.
	Run func(ctx context.Context, conn SQLiteWorkConn) error
}

// SQLiteWorkConn runs the statements of queued work on the connection
// whose transaction is about to commit.
type SQLiteWorkConn interface {
	// Exec runs one statement and reports how many rows it changed.
	Exec(ctx context.Context, query string, args ...int64) (int64, error)
	// Ints reads the integers of a query's first row into dest and reports
	// whether there was a row. A NULL column reads as zero.
	Ints(ctx context.Context, query string, dest []int64, args ...int64) (bool, error)
}

var sqliteCommitWorks struct {
	sync.Mutex
	works []*SQLiteCommitWork
}

// RegisterSQLiteCommitWork adds work to every SQLite writer connection.
// Work runs in registration order, and again while any of it queues more.
func RegisterSQLiteCommitWork(work SQLiteCommitWork) {
	if work.Name == "" || work.Setup == nil || work.Pending == "" || work.Run == nil || len(work.Tables) == 0 {
		panic("store: RegisterSQLiteCommitWork requires a name, setup, tables, pending query and run function")
	}
	sqliteCommitWorks.Lock()
	defer sqliteCommitWorks.Unlock()
	sqliteCommitWorks.works = append(sqliteCommitWorks.works, &work)
}

// sqliteCommitWorkPasses bounds how often work may queue more work for the
// same commit. Work that keeps queueing is a bug; fail the write rather
// than hold the writer forever.
const sqliteCommitWorkPasses = 16

// setupSession installs the registered session state on a writer
// connection and records which commit work is ready on it. Every connection
// runs it when it opens (sqlitePoolConnector.open, stmtDriver.Open) and
// again whenever the pool hands it to a checkout with its TEMP schema gone
// (resetSession), so its queue tables exist before any write runs on it.
func (c *sqliteConn) setupSession(ctx context.Context) {
	ready := runSQLiteSessionSetups(ctx, c.inner)
	sqliteCommitWorks.Lock()
	works := append([]*SQLiteCommitWork(nil), sqliteCommitWorks.works...)
	sqliteCommitWorks.Unlock()
	c.work, c.watched = nil, nil
	session := sqliteDriverSession{conn: c.inner}
	for _, work := range works {
		if ok, err := work.Setup(ctx, session); err != nil || !ok {
			ready = false
			continue
		}
		c.work = append(c.work, work)
		c.watched = append(c.watched, work.Tables...)
	}
	c.sessionReady = ready
}

// setupPlanSession gives a read-only connection the TEMP tables of the
// registered commit work, so that the statements the work runs can be
// planned on it, and then turns query_only on. Setup creates TEMP objects
// only: a database file opened read-only takes them, a query_only
// connection does not. The work is not attached: nothing commits here. A
// work whose schema does not exist is left out, as on a writer connection,
// where nothing can queue it.
func (c *sqliteConn) setupPlanSession(ctx context.Context) error {
	sqliteCommitWorks.Lock()
	works := append([]*SQLiteCommitWork(nil), sqliteCommitWorks.works...)
	sqliteCommitWorks.Unlock()
	session := sqliteDriverSession{conn: c.inner}
	for _, work := range works {
		if _, err := work.Setup(ctx, session); err != nil {
			return fmt.Errorf("store: %s: plan session: %w", work.Name, err)
		}
	}
	if err := session.ExecContext(ctx, "PRAGMA query_only(1)"); err != nil {
		return fmt.Errorf("configure SQLite query_only(1): %w", err)
	}
	return nil
}

// dropSession records that the connection's TEMP schema is gone. Setup
// runs again before the connection serves another caller.
func (c *sqliteConn) dropSession() {
	c.sessionReady = false
	c.work, c.watched = nil, nil
}

// queuesWork reports whether a statement outside a transaction can queue
// commit work on this connection.
func (c *stmtConn) queuesWork(kind statementKind, query string) bool {
	if c.sqliteConn == nil || len(c.work) == 0 || c.txOpen || c.working || kind&mutates == 0 {
		return false
	}
	for _, table := range c.watched {
		if strings.Contains(query, table) {
			return true
		}
	}
	return false
}

// rowStatementsOnly reports whether every statement in query reads or
// writes rows. Anything else (DDL, a PRAGMA, transaction control) either
// cannot run inside a savepoint or would end it.
func rowStatementsOnly(query string) bool {
	tokens := sqlTokens{rest: query}
	for token := tokens.next(); token != ""; token = tokens.next() {
		if token == ";" {
			continue
		}
		switch strings.ToUpper(token) {
		case "INSERT", "UPDATE", "DELETE", "REPLACE", "WITH", "SELECT", "VALUES":
		default:
			return false
		}
		for token := tokens.next(); token != "" && token != ";"; token = tokens.next() {
		}
	}
	return true
}

const (
	sqliteWorkSavepoint = "SAVEPOINT ether_commit_work"
	sqliteWorkRelease   = "RELEASE ether_commit_work"
	sqliteWorkRollback  = "ROLLBACK TO ether_commit_work"
)

// control runs one of the savepoint statements. They are the store's own
// bookkeeping and are not counted among the caller's statements.
func (c *stmtConn) control(ctx context.Context, query string) error {
	hold, err := c.prepareWork(ctx, query)
	if err != nil {
		return err
	}
	_, err = hold.exec(ctx, nil)
	_ = hold.Close()
	return err
}

// beginWork opens the savepoint a statement outside a transaction shares
// with its commit work. The returned finish runs the work and releases the
// savepoint, or rolls the statement back when it or its work failed.
func (c *stmtConn) beginWork(ctx context.Context, query string) (finish func(error) error, err error) {
	if !rowStatementsOnly(query) {
		// The script manages its own transactions or changes the schema.
		// Its statements have each committed; do their work next.
		return func(err error) error {
			if err != nil {
				return err
			}
			return c.workInSavepoint(ctx)
		}, nil
	}
	if err := c.control(ctx, sqliteWorkSavepoint); err != nil {
		return nil, err
	}
	return func(err error) error {
		if err == nil {
			err = c.commitWork(ctx)
		}
		if err == nil {
			err = c.control(ctx, sqliteWorkRelease)
		}
		if err != nil {
			// An interrupted statement has already ended the transaction
			// and the savepoint with it; then there is nothing to undo.
			undo := context.WithoutCancel(ctx)
			if c.control(undo, sqliteWorkRollback) == nil {
				_ = c.control(undo, sqliteWorkRelease)
			}
		}
		return err
	}, nil
}

func (c *stmtConn) workInSavepoint(ctx context.Context) error {
	queued := false
	for _, work := range c.work {
		pending, _, err := c.workPending(ctx, work.Pending, false)
		if err != nil {
			return fmt.Errorf("store: %s: %w", work.Name, err)
		}
		queued = queued || pending
	}
	if !queued {
		return nil
	}
	if err := c.control(ctx, sqliteWorkSavepoint); err != nil {
		return err
	}
	err := c.commitWork(ctx)
	if err == nil {
		err = c.control(ctx, sqliteWorkRelease)
	}
	if err != nil {
		undo := context.WithoutCancel(ctx)
		if c.control(undo, sqliteWorkRollback) == nil {
			_ = c.control(undo, sqliteWorkRelease)
		}
	}
	return err
}

// commitWork runs the connection's queued work. The caller holds the
// writer gate and an open transaction or savepoint.
func (c *stmtConn) commitWork(ctx context.Context) error {
	if c.sqliteConn == nil || len(c.work) == 0 || c.working {
		return nil
	}
	c.working = true
	defer func() { c.working = false }()
	probes := workProbes{rec: recorderFrom(ctx)}
	probes.held = probes.space[:0]
	for pass := 0; ; pass++ {
		ran := false
		for _, work := range c.work {
			pending, spent, err := c.workPending(ctx, work.Pending, probes.rec != nil)
			if err != nil {
				return fmt.Errorf("store: %s: %w", work.Name, err)
			}
			probes.ran(work.Pending, spent, pending)
			if !pending {
				continue
			}
			if pass == sqliteCommitWorkPasses {
				return fmt.Errorf("store: %s queued more work on each of %d passes", work.Name, pass)
			}
			// The work's statements run on the caller's context: they are
			// recorded with the caller's own.
			if err := work.Run(ctx, sqliteWorkConn{c}); err != nil {
				return fmt.Errorf("store: %s: %w", work.Name, err)
			}
			ran = true
		}
		if !ran {
			return nil
		}
	}
}

// workProbes records the probes of one commit: the questions "is anything
// queued" that precede the work.
//
// A commit that has work counts them among the caller's statements, with
// the work they found. A commit with nothing queued records none. Its
// probes read the connection's own empty queue tables and belong to
// committing, as COMMIT does, which is not a statement of the request
// either: counted, they would add the same two statements to every write
// transaction of every request and show a guardrail nothing.
type workProbes struct {
	rec recorder
	// worked is set once a probe has found work.
	worked bool
	// held are the probes that ran before one did.
	held  []workProbe
	space [4]workProbe
}

type workProbe struct {
	query string
	spent time.Duration
}

func (p *workProbes) ran(query string, spent time.Duration, found bool) {
	if p.rec == nil {
		return
	}
	if found && !p.worked {
		p.worked = true
		for _, probe := range p.held {
			recordWorkProbe(p.rec, probe.query, probe.spent)
		}
		p.held = nil
	}
	if !p.worked {
		p.held = append(p.held, workProbe{query, spent})
		return
	}
	recordWorkProbe(p.rec, query, spent)
}

// recordWorkProbe counts a probe as the one-row read it is.
func recordWorkProbe(rec recorder, query string, spent time.Duration) {
	rec.record(query, 1, spent)
	rec.addSQLCounts(statementCounts(query, false))
}

// prepareWork prepares a statement of the commit work, from the statement
// cache of the connection that holds the write. The caller holds that
// connection: the work runs only after its statement or transaction has
// taken its turn and its connection.
func (c *stmtConn) prepareWork(ctx context.Context, query string) (stmtHold, error) {
	if c.sqliteConn == nil {
		return stmtHold{}, driver.ErrBadConn
	}
	stmt, err := c.sqliteConn.prepare(ctx, c, query, classifySQL(query, false))
	if err != nil {
		return stmtHold{}, err
	}
	return stmt.(stmtHold), nil
}

// workPending asks whether the connection has queued work. It runs before
// every commit; see workProbes for how it is counted. spent is measured
// only for a caller that records its statements.
func (c *stmtConn) workPending(ctx context.Context, query string, timed bool) (pending bool, spent time.Duration, err error) {
	hold, err := c.prepareWork(ctx, query)
	if err != nil {
		return false, 0, err
	}
	defer hold.Close()
	var start time.Time
	if timed {
		start = time.Now()
	}
	rows, err := hold.run(ctx, nil)
	if err != nil {
		return false, 0, err
	}
	c.probe[0] = nil
	err = rows.Next(c.probe[:])
	_ = rows.Close()
	if err != nil {
		return false, 0, err
	}
	if timed {
		spent = time.Since(start)
	}
	switch value := c.probe[0].(type) {
	case int64:
		return value != 0, spent, nil
	case bool:
		return value, spent, nil
	}
	return false, 0, errors.New("pending query did not return a boolean")
}

type sqliteWorkConn struct{ c *stmtConn }

func sqliteWorkArgs(args []int64) []driver.NamedValue {
	if len(args) == 0 {
		return nil
	}
	named := make([]driver.NamedValue, len(args))
	for i, arg := range args {
		named[i] = driver.NamedValue{Ordinal: i + 1, Value: arg}
	}
	return named
}

func (w sqliteWorkConn) Exec(ctx context.Context, query string, args ...int64) (int64, error) {
	hold, err := w.c.prepareWork(ctx, query)
	if err != nil {
		return 0, err
	}
	defer hold.Close()
	result, err := hold.ExecContext(ctx, sqliteWorkArgs(args))
	if err != nil {
		return 0, err
	}
	return result.RowsAffected()
}

func (w sqliteWorkConn) Ints(ctx context.Context, query string, dest []int64, args ...int64) (bool, error) {
	hold, err := w.c.prepareWork(ctx, query)
	if err != nil {
		return false, err
	}
	defer hold.Close()
	rows, err := hold.QueryContext(ctx, sqliteWorkArgs(args))
	if err != nil {
		return false, err
	}
	defer rows.Close()
	values := make([]driver.Value, len(rows.Columns()))
	if len(values) < len(dest) {
		return false, fmt.Errorf("store: query returns %d columns, want %d", len(values), len(dest))
	}
	if err := rows.Next(values); err != nil {
		if errors.Is(err, io.EOF) {
			return false, nil
		}
		return false, err
	}
	for i := range dest {
		switch value := values[i].(type) {
		case int64:
			dest[i] = value
		case bool:
			dest[i] = 0
			if value {
				dest[i] = 1
			}
		case nil:
			dest[i] = 0
		default:
			return false, fmt.Errorf("store: column %d is not an integer", i+1)
		}
	}
	return true, nil
}

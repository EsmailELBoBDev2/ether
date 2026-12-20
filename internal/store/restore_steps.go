package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// A logical restore into PostgreSQL commits in steps: one transaction per
// table, per derived-state rebuild and per restore hook. A single
// transaction over the whole schema holds a lock on every table and index
// it touches until commit, thousands of them, beyond the server's default
// lock table (max_locks_per_transaction 64 × max_connections 100), so a
// large restore failed with "out of shared memory".
//
// The steps never leave a database that looks usable. The first step
// records the restore in logical_restore_state together with the target's
// pre-restore rows (migration seeds) and the triggers it suspends; the last
// step deletes that record in the same transaction that writes the import
// receipt. Until then:
//   - the server refuses to start on the database (RestoreUnfinished);
//   - a later restore into it, such as the next start retrying a backup
//     import, first returns it to its pre-restore state (resetRestore).
//
// SQLite restores keep one transaction; its single writer has no lock table.

const (
	logicalRestoreState = "logical_restore_state"
	// restoreLockKey serializes restores into one schema across sessions.
	restoreLockKey int32 = 0x45745273
	// restoreStepTables bounds the tables one step of a schema-wide
	// operation (emptiness check, reset, trigger changes) locks.
	restoreStepTables = 40
)

func init() {
	RegisterLocalTable(logicalRestoreState)
}

// ErrRestoreUnfinished means a PostgreSQL database holds a logical restore
// that stopped before it finished.
var ErrRestoreUnfinished = errors.New("store: an earlier restore into this database did not finish")

// RestoreUnfinished reports whether db holds an unfinished logical restore.
// The server must not run on such a database: restore the backup again (or
// copy the database again) to finish it, or use a new, empty database.
func RestoreUnfinished(ctx context.Context, db *sql.DB) (bool, error) {
	if DialectOf(db) != Postgres {
		return false, nil
	}
	return restoreMarked(ctx, db)
}

func restoreMarked(ctx context.Context, q queryer) (bool, error) {
	var marked bool
	err := q.QueryRowContext(ctx, `SELECT to_regclass(quote_ident(current_schema())||'.`+logicalRestoreState+`') IS NOT NULL`).Scan(&marked)
	if err != nil || !marked {
		return false, err
	}
	err = q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM `+logicalRestoreState+`)`).Scan(&marked)
	return marked, err
}

// restoreRun is a logical restore's current transaction. On PostgreSQL it
// lives on one session (temporary tables and session settings persist
// across steps) and step commits it and begins the next.
type restoreRun struct {
	db    *sql.DB
	conn  *sql.Conn
	tx    *sql.Tx
	split bool
	// builders builds the loaded tables' indexes on other sessions
	// (restore_indexes.go); nil builds them in the restore's own step.
	builders *indexBuilders
	// pendingIndexes are set aside by the running restore hook.
	pendingIndexes []deferredIndex
}

func (r *restoreRun) begin(ctx context.Context) (*sql.Tx, error) {
	var err error
	if r.conn != nil {
		r.tx, err = r.conn.BeginTx(ctx, nil)
	} else {
		r.tx, err = r.db.BeginTx(ctx, nil)
	}
	return r.tx, err
}

// step commits the work so far on PostgreSQL and begins the next
// transaction. On SQLite the restore stays in one transaction.
func (r *restoreRun) step(ctx context.Context) (*sql.Tx, error) {
	if !r.split {
		return r.tx, nil
	}
	tx := r.tx
	r.tx = nil
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return r.begin(ctx)
}

func (r *restoreRun) rollback() {
	if r.tx != nil {
		_ = r.tx.Rollback()
	}
}

// lockRestore takes the schema's restore lock on the run's session.
func (r *restoreRun) lockRestore(ctx context.Context) (func(), error) {
	var acquired bool
	if err := r.conn.QueryRowContext(ctx, `SELECT pg_try_advisory_lock(?, hashtext(current_schema()))`, restoreLockKey).Scan(&acquired); err != nil {
		return nil, err
	}
	if !acquired {
		return nil, errors.New("store: another restore into this database is running")
	}
	return func() {
		// A session whose unlock fails is discarded, which drops the lock.
		if _, err := r.conn.ExecContext(context.WithoutCancel(ctx), `SELECT pg_advisory_unlock(?, hashtext(current_schema()))`, restoreLockKey); err != nil {
			_ = r.conn.Raw(func(any) error { return driver.ErrBadConn })
		}
	}, nil
}

// restoreState is what a reset needs to return the target to its state
// before the restore began.
type restoreState struct {
	Triggers []restoreStateTrigger `json:"triggers"`
	Seeds    []restoreSeed         `json:"seeds"`
}

type restoreStateTrigger struct {
	Table     string `json:"table"`
	Qualified string `json:"qualified"`
	Name      string `json:"name"`
	Enabled   string `json:"enabled"`
}

type restoreSeed struct {
	Table string          `json:"table"`
	Rows  json.RawMessage `json:"rows"`
}

func stateTriggers(triggers []suspendedTrigger) []restoreStateTrigger {
	out := make([]restoreStateTrigger, len(triggers))
	for i, t := range triggers {
		out[i] = restoreStateTrigger{Table: t.table, Qualified: t.qualified, Name: t.name, Enabled: t.enabled}
	}
	return out
}

func (t restoreStateTrigger) trigger() suspendedTrigger {
	return suspendedTrigger{table: t.Table, name: t.Name, qualified: t.Qualified, enabled: t.Enabled}
}

// schemaTables lists every base table in the schema except the migration
// ledger and the restore records.
func schemaTables(ctx context.Context, q queryer) ([]string, error) {
	rows, err := q.QueryContext(ctx, `SELECT c.relname FROM pg_class c
		WHERE c.relnamespace=current_schema()::regnamespace AND c.relkind IN ('r','p') AND NOT c.relispartition
		ORDER BY c.relname`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		if name != "schema_migrations" && name != logicalRestoreState && name != logicalRestoreIndexes {
			out = append(out, name)
		}
	}
	return out, rows.Err()
}

// occupiedTables returns the tables that hold at least one row, a few
// tables per step so the read does not lock the whole schema at once.
func occupiedTables(ctx context.Context, run *restoreRun, tables []string) ([]string, error) {
	var out []string
	for i, table := range tables {
		var any bool
		if err := run.tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM `+quoteIdent(table)+`)`).Scan(&any); err != nil {
			return nil, err
		}
		if any {
			out = append(out, table)
		}
		if (i+1)%restoreStepTables == 0 {
			if _, err := run.step(ctx); err != nil {
				return nil, err
			}
		}
	}
	return out, nil
}

// snapshotRows records the rows of the occupied tables (migration seeds and
// their derived rows), parents first, before the restore writes anything.
func snapshotRows(ctx context.Context, tx *sql.Tx, occupied []string) ([]restoreSeed, error) {
	ordered, err := orderedTables(ctx, tx, Postgres, occupied)
	if err != nil {
		return nil, err
	}
	seeds := make([]restoreSeed, 0, len(ordered))
	for _, table := range ordered {
		var rows string
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE(json_agg(x),'[]')::text FROM `+quoteIdent(table)+` x`).Scan(&rows); err != nil {
			return nil, fmt.Errorf("record %s before restore: %w", table, err)
		}
		seeds = append(seeds, restoreSeed{Table: table, Rows: json.RawMessage(rows)})
	}
	return seeds, nil
}

// markRestore records the restore with the target's earlier rows and the
// triggers it is about to suspend.
func markRestore(ctx context.Context, tx *sql.Tx, seeds []restoreSeed, triggers []suspendedTrigger) error {
	state := restoreState{Seeds: seeds, Triggers: stateTriggers(triggers)}
	data, err := json.Marshal(state)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS `+logicalRestoreState+` (id INTEGER PRIMARY KEY CHECK (id=1), state TEXT NOT NULL);
		CREATE TABLE IF NOT EXISTS `+logicalRestoreIndexes+` (name TEXT PRIMARY KEY, definition TEXT NOT NULL)`); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO `+logicalRestoreState+`(id,state) VALUES (1,?)`, string(data))
	return err
}

// disableEach turns the suspended triggers off, a few tables per step.
func disableEach(ctx context.Context, run *restoreRun, triggers []suspendedTrigger) error {
	return setRestoreTriggers(ctx, run, stateTriggers(triggers), func(t suspendedTrigger, tx *sql.Tx) error {
		return t.disablePostgres(ctx, tx)
	})
}

// finishRestore ends the restore in its last transaction.
func finishRestore(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, `DELETE FROM `+logicalRestoreState)
	return err
}

// resetRestore returns a database holding an unfinished restore to its
// state before that restore: every table emptied, the recorded rows put
// back with triggers off (they are the complete earlier state, derived rows
// included), any index it set aside built again, then the recorded triggers
// re-enabled as they were.
func resetRestore(ctx context.Context, run *restoreRun) error {
	var raw string
	if err := run.tx.QueryRowContext(ctx, `SELECT state FROM `+logicalRestoreState+` WHERE id=1`).Scan(&raw); err != nil {
		return fmt.Errorf("read unfinished restore: %w", err)
	}
	var state restoreState
	if err := json.Unmarshal([]byte(raw), &state); err != nil {
		return fmt.Errorf("read unfinished restore: %w", err)
	}
	WorkProgress(ctx, "restore_reset", 0, 0)
	// The earlier attempt may have stopped with any of its triggers off or
	// back on. Turn them all off while the rows go back.
	if err := setRestoreTriggers(ctx, run, state.Triggers, func(t suspendedTrigger, tx *sql.Tx) error {
		return t.disablePostgres(ctx, tx)
	}); err != nil {
		return err
	}
	tables, err := schemaTables(ctx, run.tx)
	if err != nil {
		return err
	}
	for start := 0; start < len(tables); start += restoreStepTables {
		names := make([]string, 0, restoreStepTables)
		for _, table := range tables[start:min(start+restoreStepTables, len(tables))] {
			names = append(names, quoteIdent(table))
		}
		if _, err := run.tx.ExecContext(ctx, `TRUNCATE `+strings.Join(names, ",")+` CASCADE`); err != nil {
			return fmt.Errorf("clear unfinished restore: %w", err)
		}
		if _, err := run.step(ctx); err != nil {
			return err
		}
	}
	for _, seed := range state.Seeds {
		generated, err := generatedColumns(ctx, run.tx, Postgres, seed.Table)
		if err != nil {
			return err
		}
		server, err := serverColumnNames(ctx, run.tx, seed.Table)
		if err != nil {
			return err
		}
		cols := make([]string, 0, len(server))
		for _, c := range server {
			if !generated[c] {
				cols = append(cols, quoteIdent(c))
			}
		}
		list := strings.Join(cols, ",")
		if _, err := run.tx.ExecContext(ctx, `INSERT INTO `+quoteIdent(seed.Table)+`(`+list+`) OVERRIDING SYSTEM VALUE
			SELECT `+list+` FROM json_populate_recordset(NULL::`+quoteIdent(seed.Table)+`, CAST(? AS json))`, string(seed.Rows)); err != nil {
			return fmt.Errorf("put back %s: %w", seed.Table, err)
		}
	}
	if _, err := run.step(ctx); err != nil {
		return err
	}
	// Indexes the earlier attempt set aside and never built.
	if err := rebuildRecordedIndexes(ctx, run.tx); err != nil {
		return err
	}
	if _, err := run.step(ctx); err != nil {
		return err
	}
	if err := setRestoreTriggers(ctx, run, state.Triggers, func(t suspendedTrigger, tx *sql.Tx) error {
		return t.resume(ctx, tx, Postgres)
	}); err != nil {
		return err
	}
	if err := finishRestore(ctx, run.tx); err != nil {
		return err
	}
	_, err = run.step(ctx)
	return err
}

// setRestoreTriggers applies change to each trigger, committing after every
// few tables.
func setRestoreTriggers(ctx context.Context, run *restoreRun, triggers []restoreStateTrigger, change func(suspendedTrigger, *sql.Tx) error) error {
	tables := 0
	last := ""
	for _, t := range triggers {
		if t.Table != last {
			last = t.Table
			if tables++; tables%restoreStepTables == 0 {
				if _, err := run.step(ctx); err != nil {
					return err
				}
			}
		}
		if err := change(t.trigger(), run.tx); err != nil {
			return err
		}
	}
	_, err := run.step(ctx)
	return err
}

func serverColumnNames(ctx context.Context, tx *sql.Tx, table string) ([]string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT * FROM `+quoteIdent(table)+` WHERE 1=0`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return rows.Columns()
}

package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"weak"
)

// Online upgrades.
//
// Opening a SQLite database with Options.OnlineUpgrade applies, before the
// server listens, only the part of each pending migration whose cost does
// not follow the size of the data: its tables, columns, triggers and views.
// Everything else is deferred and finished while the server runs:
//
//   - A chunked migration (RegisterSQLiteChunks) runs its first chunk, the
//     one that installs its schema, and leaves the backfill to the online
//     work queue: one chunk per background-writer turn, behind every
//     foreground writer. Each backfill is a unit of that queue of its own.
//     Those that do not wait for one another take turns, so a short one is
//     finished long before a long one.
//   - A migration that only creates or drops plain indexes is built on the
//     upgrade-index path, one index per interruptible writer turn. It is
//     applied in its place instead when a migration the upgrade applies
//     after it was written to run after it: one that names one of its
//     indexes, or that drops or renames what one of them is built on
//     (keepsItsPlace). A migration applied by Go code is read from what it
//     declares it does by name (RegisterSQLiteSchemaChanges).
//   - A migration that follows a deferred one (same component, or a component
//     registered after it) waits for it and is then applied in its place.
//
// A deferred migration is recorded in schema_migrations only when its work
// is complete. The ledger, the cursors in schema_migration_progress and, for
// an index-only migration, the indexes the schema holds are the whole durable
// state: every start rebuilds the same plan from them, and an offline Migrate
// finishes the same work inline. Code that reads what a deferred migration
// builds asks Applied first and, until it says yes, serves from the
// structures the previous release used.
//
// A deferred migration cannot stop the server from starting. What goes wrong
// with it goes wrong after the server listens. Then:
//
//   - It is not recorded, and what the failed turn wrote is undone with its
//     transaction. Chunks and indexes committed by earlier turns stay; the
//     cursor and the schema say where to continue.
//   - It is tried again: a second later, then twice as long after each
//     failure in a row, up to a minute (onlineRetryDelay), for as long as the
//     server runs. Nothing gives up on it.
//   - Every failure is reported to the server's log by the loop that ran it,
//     and OnlineUpgrade lists it (Failed) until an attempt succeeds, so the
//     console can say that the upgrade is not finishing.
//   - Applied stays false, so its readers stay on what the previous release
//     used, and the steps that wait for it (needs) do not start. Steps that
//     never depended on it carry on.
//
// A new migration must keep to this. Work that follows the size of a table
// belongs in chunks after the first, or in an index-only migration. The
// upgrade guardrail test fails a migration that reads or writes rows in
// proportion to the library before the server listens.

type onlineKind uint8

const (
	onlineBackfill onlineKind = iota + 1
	onlineIndexes
	onlineHeld
)

// onlineIndexOp is one statement of an index-only migration, rewritten so
// that running it twice is harmless.
type onlineIndexOp struct {
	name   string
	sql    string
	drop   bool
	strict bool // the original statement fails when already applied
	// shape is what a created index is built on (indexShape). It tells the
	// index of this migration from another one that has its name. table is
	// the table in it.
	shape string
	table string
}

type onlineStep struct {
	m     migration
	kind  onlineKind
	ops   []onlineIndexOp
	needs []*onlineStep
	// The fields below are guarded by onlineUpgrade.mu.
	finished bool
	want     *SQLiteIndex // an index the backfill asked for before it continues
	chunks   int
	maxRows  int64
	// An index build that failed: how often in a row, with what, and when it
	// is next due. The online work queue keeps the same for the chunks and
	// held migrations it runs.
	failures int
	failure  string
	retryAt  time.Time
}

type onlineRepair struct {
	m       migration
	after   *onlineStep
	drained bool
	claimed bool
}

type onlineUpgrade struct {
	gate *writeGate
	log  *slog.Logger

	mu      sync.Mutex
	steps   []*onlineStep
	repairs []*onlineRepair
	working string
}

type onlineIndexKey struct{}

// indexWanted is returned through a chunk when it needs an index that an
// online upgrade builds outside the chunk's transaction.
type indexWanted struct{ index SQLiteIndex }

func (w *indexWanted) Error() string {
	return "store: index " + w.index.Name + " is built outside this migration chunk"
}

const onlineUpgradeWork = "schema upgrade"

func init() {
	RegisterOnlineSource(onlineUpgradeWork, func(ctx context.Context, db *sql.DB) error {
		if p := onlineUpgradeOf(ctx, db); p != nil {
			p.resume(db)
		}
		return nil
	})
}

func migrationName(m migration) string {
	return fmt.Sprintf("%s/%d", m.component, m.version)
}

func onlineUpgradeOf(ctx context.Context, db *sql.DB) *onlineUpgrade {
	gate := gateOfDB(ctx, db)
	if gate == nil {
		return nil
	}
	return gate.online.Load()
}

var (
	onlineCreateIndex = regexp.MustCompile(`(?is)^CREATE\s+INDEX\s+(IF\s+NOT\s+EXISTS\s+)?"?([A-Za-z_][A-Za-z_0-9]*)"?\s+(ON\s.+)$`)
	onlineDropIndex   = regexp.MustCompile(`(?is)^DROP\s+INDEX\s+(IF\s+EXISTS\s+)?"?([A-Za-z_][A-Za-z_0-9]*)"?$`)
)

// sqlStatements splits a migration script at the semicolons outside its
// literals and drops its comments. A trigger body comes apart too: its
// pieces are not index statements, and topLevelStatements joins them again.
func sqlStatements(script string) []string {
	var out []string
	var current strings.Builder
	flush := func() {
		if statement := strings.TrimSpace(current.String()); statement != "" {
			out = append(out, statement)
		}
		current.Reset()
	}
	for _, part := range splitSQL(script) {
		if !part.code {
			if strings.HasPrefix(part.text, "--") || strings.HasPrefix(part.text, "/*") {
				current.WriteByte(' ')
			} else {
				current.WriteString(part.text)
			}
			continue
		}
		text := part.text
		for {
			before, after, found := strings.Cut(text, ";")
			current.WriteString(before)
			if !found {
				break
			}
			flush()
			text = after
		}
	}
	flush()
	return out
}

// onlineIndexOps reads a migration that does nothing but create and drop
// plain indexes. Anything else, a unique index included (writers rely on it
// for conflict handling the moment it is declared), returns nil.
func onlineIndexOps(m migration) []onlineIndexOp {
	if m.sqliteApply != nil || m.sqliteChunk != nil || m.sqliteRepair != nil || len(m.sqliteIndexes) != 0 {
		return nil
	}
	var ops []onlineIndexOp
	seen := map[string]bool{}
	for _, statement := range sqlStatements(m.sqlFor(SQLite)) {
		var op onlineIndexOp
		if match := onlineCreateIndex.FindStringSubmatch(statement); match != nil {
			shape := indexShape(match[3])
			op = onlineIndexOp{
				name: match[2], sql: "CREATE INDEX IF NOT EXISTS " + match[2] + " " + match[3],
				strict: match[1] == "", shape: shape, table: indexTable(shape),
			}
		} else if match := onlineDropIndex.FindStringSubmatch(statement); match != nil {
			op = onlineIndexOp{name: match[2], sql: "DROP INDEX IF EXISTS " + match[2], drop: true, strict: match[1] == ""}
		} else {
			return nil
		}
		// Dropping and creating one name cannot be told apart from a
		// half-finished run by looking at the schema. SQLite compares the
		// names of indexes without regard to case.
		key := strings.ToLower(op.name)
		if seen[key] {
			return nil
		}
		seen[key] = true
		ops = append(ops, op)
	}
	return ops
}

func sqliteIndexExists(ctx context.Context, q queryer, name string) (bool, error) {
	var exists bool
	err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM main.sqlite_schema WHERE type='index' AND name=?)`, name).Scan(&exists)
	return exists, err
}

func isSQLSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f' || c == '\v'
}

// indexShape is what a CREATE INDEX statement builds its index on, from ON to
// its end, as the list of its tokens: no comment and no layout, a name
// without its quotes, and everything but a string in lower case. Two
// statements of the same shape create the same index.
//
// The text SQLite keeps for an index does not stay as it was written. A
// rename of its table, or of a column it names, rewrites it with the new name
// in quotes, and what moves a table to a new one (the catalogue's tiers)
// creates its indexes again from the text it found, laid out its own way. The
// shape is the same after either, so an index this migration built is still
// taken for its own.
func indexShape(on string) string {
	var out strings.Builder
	token := func(text string) {
		if out.Len() != 0 {
			out.WriteByte(' ')
		}
		out.WriteString(text)
	}
	for _, part := range splitSQL(on) {
		switch {
		case part.code:
			for i := 0; i < len(part.text); {
				switch c := part.text[i]; {
				case isSQLSpace(c):
					i++
				case isIdentByte(c):
					start := i
					for i < len(part.text) && isIdentByte(part.text[i]) {
						i++
					}
					token(strings.ToLower(part.text[start:i]))
				default:
					token(part.text[i : i+1])
					i++
				}
			}
		case strings.HasPrefix(part.text, "--"), strings.HasPrefix(part.text, "/*"):
		case strings.HasPrefix(part.text, `"`):
			token(unquotedName(part.text))
		default:
			token(part.text)
		}
	}
	return out.String()
}

// unquotedName is a double-quoted name as it reads without its quotes, when
// it is one that needs none.
func unquotedName(quoted string) string {
	if len(quoted) < 3 || !strings.HasSuffix(quoted, `"`) {
		return quoted
	}
	name := quoted[1 : len(quoted)-1]
	for i := 0; i < len(name); i++ {
		if !isIdentByte(name[i]) {
			return quoted
		}
	}
	return strings.ToLower(name)
}

// indexTable is the table the index of a shape is built on.
func indexTable(shape string) string {
	fields := strings.Fields(shape)
	if len(fields) > 3 && fields[2] == "." {
		return fields[3]
	}
	if len(fields) > 1 {
		return fields[1]
	}
	return ""
}

// storedIndexShape is the shape of the plain index a statement kept in
// sqlite_schema defines. ok is false for anything else, a unique index
// included. SQLite keeps the text of a CREATE INDEX from the name of the
// index to the end of the statement, so the index a migration built has the
// shape of the migration's own statement, whether an online build ran the
// rewritten statement or an offline upgrade ran the script, and keeps it
// through every rewrite indexShape allows for.
func storedIndexShape(statement string) (shape string, ok bool) {
	pieces := sqlStatements(statement)
	if len(pieces) != 1 {
		return "", false
	}
	match := onlineCreateIndex.FindStringSubmatch(pieces[0])
	if match == nil {
		return "", false
	}
	return indexShape(match[3]), true
}

// indexOpsDone reports, for each statement of an index-only migration,
// whether the schema already holds its result: the index it creates exists
// as the statement defines it, the index it drops is gone. An interrupted
// online build leaves a migration partly that way, and an online build and an
// offline upgrade both continue from there. The schema is the cursor of an
// index-only migration.
//
// A name alone proves nothing. An index of that name that is built on
// something else is not this migration's index, whoever created it, and the
// statement that creates it fails as it does when SQLite runs it. That error
// is returned for the whole migration, so none of its statements runs beside
// an index that is not its own. A statement written with IF NOT EXISTS takes
// what it finds, as it always has.
func indexOpsDone(ctx context.Context, q queryer, ops []onlineIndexOp) ([]bool, error) {
	names := make([]any, len(ops))
	for i, op := range ops {
		names[i] = op.name
	}
	// SQLite compares the names of indexes without regard to case.
	rows, err := q.QueryContext(ctx, `SELECT name, COALESCE(sql,'') FROM main.sqlite_schema
		WHERE type='index' AND name COLLATE NOCASE IN (`+Placeholders(len(names))+`)`, names...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	stored := make(map[string]string, len(ops))
	for rows.Next() {
		var name, statement string
		if err := rows.Scan(&name, &statement); err != nil {
			return nil, err
		}
		stored[strings.ToLower(name)] = statement
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	done := make([]bool, len(ops))
	for i, op := range ops {
		statement, exists := stored[strings.ToLower(op.name)]
		switch {
		case op.drop:
			done[i] = !exists
		case !exists:
		case !op.strict:
			done[i] = true
		default:
			if shape, ok := storedIndexShape(statement); !ok || shape != op.shape {
				return nil, fmt.Errorf("index %s already exists and is not the index this migration creates", op.name)
			}
			done[i] = true
		}
	}
	return done, nil
}

// partlyApplied reports whether an index-only migration's own statements
// would fail because an interrupted online build already ran some of them.
// It fails when one of them would fail for another reason: an index that is
// not the migration's has one of its names.
func partlyApplied(ctx context.Context, q queryer, ops []onlineIndexOp) (bool, error) {
	done, err := indexOpsDone(ctx, q, ops)
	if err != nil {
		return false, err
	}
	for i, op := range ops {
		if op.strict && done[i] {
			return true, nil
		}
	}
	return false, nil
}

// applySQLiteMigration runs one unchunked migration in tx and records it.
func applySQLiteMigration(ctx context.Context, tx *sql.Tx, m migration) error {
	var err error
	if m.sqliteApply != nil {
		// sqliteApply is SQLite-only. PostgreSQL goes through migratePostgres.
		err = m.sqliteApply(ctx, tx)
	} else {
		ops := onlineIndexOps(m)
		resumed := false
		if ops != nil {
			if resumed, err = partlyApplied(ctx, tx, ops); err != nil {
				return err
			}
		}
		if resumed {
			for _, op := range ops {
				if _, err = tx.ExecContext(ctx, op.sql); err != nil {
					break
				}
			}
		} else {
			_, err = tx.ExecContext(ctx, m.sqlFor(SQLite))
		}
	}
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO schema_migrations(component, version) VALUES (?, ?)`,
		m.component, m.version); err != nil {
		return err
	}
	WorkProgress(ctx, "statistics", 0, 0)
	if err := analyseNewIndexes(ctx, tx); err != nil {
		return fmt.Errorf("statistics: %w", err)
	}
	return nil
}

func migrationApplied(ctx context.Context, q queryer, m migration) (bool, error) {
	var applied bool
	err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE component=? AND version=?)`,
		m.component, m.version).Scan(&applied)
	return applied, err
}

// dependencyClosure is component and everything it was registered after.
func dependencyClosure(component string) map[string]bool {
	regMu.Lock()
	defer regMu.Unlock()
	seen := map[string]bool{component: true}
	stack := []string{component}
	for len(stack) != 0 {
		current := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		for dependency := range dependencies[current] {
			if !seen[dependency] {
				seen[dependency] = true
				stack = append(stack, dependency)
			}
		}
	}
	return seen
}

func mentionsIdentifier(text, name string) bool {
	for from := 0; ; {
		at := strings.Index(text[from:], name)
		if at < 0 {
			return false
		}
		start, end := from+at, from+at+len(name)
		if (start == 0 || !isIdentByte(text[start-1])) && (end == len(text) || !isIdentByte(text[end])) {
			return true
		}
		from = end
	}
}

// sqliteNames is what a migration does to SQLite's schema by name: its
// script, and the statements its Go code declares (RegisterSQLiteSchemaChanges).
// The script of a Go-applied migration is often only "SELECT 1;".
func (m migration) sqliteNames() string {
	script := m.sqlFor(SQLite)
	if m.sqliteSchema == "" {
		return script
	}
	return script + "\n;\n" + m.sqliteSchema
}

// tableChange is a statement that takes a table, or one of its columns, away
// from under the indexes on it: the table is dropped or renamed (column is
// ""), or the column is renamed.
type tableChange struct{ table, column string }

var (
	laterDropTable    = regexp.MustCompile(`(?is)^DROP\s+TABLE\s+(?:IF\s+EXISTS\s+)?"?([A-Za-z_][A-Za-z_0-9]*)"?`)
	laterRenameTable  = regexp.MustCompile(`(?is)^ALTER\s+TABLE\s+"?([A-Za-z_][A-Za-z_0-9]*)"?\s+RENAME\s+TO\s`)
	laterRenameColumn = regexp.MustCompile(`(?is)^ALTER\s+TABLE\s+"?([A-Za-z_][A-Za-z_0-9]*)"?\s+RENAME\s+(?:COLUMN\s+)?"?([A-Za-z_][A-Za-z_0-9]*)"?\s+TO\s`)

	// Every index-only migration of an upgrade asks about every migration
	// after it, so each script is read once.
	tableChangesOf sync.Map // script -> []tableChange
)

// tableChanges lists the table changes in a migration script. Dropping a
// column is not one: SQLite refuses to drop a column an index names, so a
// script that does it has dropped that index first, by its name.
func tableChanges(script string) []tableChange {
	if cached, ok := tableChangesOf.Load(script); ok {
		return cached.([]tableChange)
	}
	var changes []tableChange
	for _, statement := range sqlStatements(script) {
		if match := laterDropTable.FindStringSubmatch(statement); match != nil {
			changes = append(changes, tableChange{table: match[1]})
		} else if match := laterRenameTable.FindStringSubmatch(statement); match != nil {
			changes = append(changes, tableChange{table: match[1]})
		} else if match := laterRenameColumn.FindStringSubmatch(statement); match != nil {
			changes = append(changes, tableChange{table: match[1], column: strings.ToLower(match[2])})
		}
	}
	tableChangesOf.Store(script, changes)
	return changes
}

// keepsItsPlace reports whether a later migration was written to run after
// the index-only migration ops are: its script, or what its Go code declares
// it does by name (RegisterSQLiteSchemaChanges), names one of their indexes,
// drops or renames a table one of them is built on, or renames a column one
// of them names. Run before them it would leave their statements something
// other than what they were written for, or nothing to build on: an index on
// a table that a later migration drops could never be built once the table
// is gone, and a later DROP INDEX of one of their indexes would fail, or run
// before the index exists and leave it to be built afterwards.
func keepsItsPlace(ops []onlineIndexOp, later []migration) bool {
	for _, follower := range later {
		script := follower.sqliteNames()
		for _, op := range ops {
			if mentionsIdentifier(script, op.name) {
				return true
			}
		}
		for _, change := range tableChanges(script) {
			for _, op := range ops {
				if op.drop || !strings.EqualFold(op.table, change.table) {
					continue
				}
				if change.column == "" || mentionsIdentifier(op.shape, change.column) {
					return true
				}
			}
		}
	}
	return false
}

// admit decides, while the database opens, whether m is finished after the
// server listens. later holds the pending migrations that follow it. It
// reports true when the caller has nothing more to do for m now.
func (p *onlineUpgrade) admit(ctx context.Context, db *sql.DB, m migration, later []migration) (bool, error) {
	closure := dependencyClosure(m.component)
	var needs []*onlineStep
	blocked := false
	for _, s := range p.steps {
		if closure[s.m.component] {
			needs = append(needs, s)
			blocked = blocked || s.kind != onlineIndexes
		}
	}
	step := &onlineStep{m: m, needs: needs}
	switch ops := onlineIndexOps(m); {
	case m.sqliteChunk != nil:
		if _, err := db.ExecContext(ctx, createMigrationProgress); err != nil {
			return false, err
		}
		if !blocked {
			// The first chunk installs the migration's schema. It runs
			// now, exactly once: a cursor shows it already did.
			var cursor string
			err := db.QueryRowContext(ctx, `SELECT cursor FROM schema_migration_progress WHERE component=? AND version=?`,
				m.component, m.version).Scan(&cursor)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return false, err
			}
			if cursor == "" {
				done, err := migrateSQLiteChunk(context.WithValue(ctx, onlineIndexKey{}, true), db, m)
				var want *indexWanted
				if err != nil && !errors.As(err, &want) {
					return false, err
				}
				if done {
					return true, nil
				}
			}
		}
		step.kind = onlineBackfill
	case ops != nil:
		// A later migration that names one of these indexes, or that takes
		// away what they are built on, was written to run after them. Keep
		// the order by applying this one now; the guardrail test fails it if
		// the table holds rows.
		if !blocked && keepsItsPlace(ops, later) {
			return false, nil
		}
		// Whatever its statements find when their turn comes is found then,
		// after the server listens: a deferred migration never stops the
		// server from starting.
		step.kind, step.ops = onlineIndexes, ops
	case blocked:
		step.kind = onlineHeld
	default:
		return false, nil
	}
	// The row marks the migration as begun, so a restart continues this
	// upgrade instead of taking a new snapshot for it.
	if _, err := db.ExecContext(ctx, createMigrationProgress); err != nil {
		return false, err
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO schema_migration_progress(component,version,cursor) VALUES(?,?,'')
		ON CONFLICT(component,version) DO NOTHING`, m.component, m.version); err != nil {
		return false, err
	}
	p.steps = append(p.steps, step)
	return true, nil
}

// stepFor returns the unfinished step that still has to apply m, if any.
func (p *onlineUpgrade) stepFor(m migration) *onlineStep {
	for _, s := range p.steps {
		if s.m.component == m.component && s.m.version == m.version {
			return s
		}
	}
	return nil
}

func (s *onlineStep) ready() bool {
	for _, need := range s.needs {
		if !need.finished {
			return false
		}
	}
	return true
}

// runnable reports whether a backfill or a held migration can make progress
// now. A step waits for the earlier steps it was registered after (needs) and
// for an index it asked for. The caller holds onlineUpgrade.mu.
func (s *onlineStep) runnable() bool {
	return !s.finished && s.kind != onlineIndexes && s.want == nil && s.ready()
}

// startable lists the backfills and held migrations that can make progress
// now.
func (p *onlineUpgrade) startable() []*onlineStep {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.gate.snapshotFenced() {
		return nil
	}
	var out []*onlineStep
	for _, s := range p.steps {
		if s.runnable() {
			out = append(out, s)
		}
	}
	return out
}

// stepWorkKey names the unit of online work that runs s.
func stepWorkKey(s *onlineStep) string {
	return onlineUpgradeWork + " " + migrationName(s.m)
}

func (p *onlineUpgrade) finish(s *onlineStep) {
	name := migrationName(s.m)
	p.mu.Lock()
	already := s.finished
	s.finished, s.want = true, nil
	s.failures, s.failure, s.retryAt = 0, "", time.Time{}
	if p.working == name {
		p.working = ""
	}
	left := 0
	for _, other := range p.steps {
		if !other.finished {
			left++
		}
	}
	p.mu.Unlock()
	if already {
		return
	}
	p.log.Info("store: finished an upgrade step in the background", "migration", name, "remaining", left)
}

func (p *onlineUpgrade) setWorking(name string) {
	p.mu.Lock()
	p.working = name
	p.mu.Unlock()
}

// resume queues every backfill and held migration that can run now, or the
// repairs when none can. It never blocks and never runs the work itself.
//
// Each step is a unit of online work of its own. The queue gives its units
// turns, a chunk each: a backfill of a few chunks is not kept waiting for one
// of thousands, and what reads around it until it is recorded (Applied) does
// so for minutes rather than for the whole upgrade. The queue also retries
// each unit by itself. A step that fails waits longer after every failure in
// a row, up to onlineRetryCap, while the steps that never depended on it
// carry on at their own pace, and it is never dropped.
//
// The repairs come last, as they do offline: they drain what the migrations
// queued, so they wait for every step that can still run, a failing one
// included.
func (p *onlineUpgrade) resume(db *sql.DB) {
	steps := p.startable()
	for _, s := range steps {
		SubmitOnlineWork(db, stepWorkKey(s), p.work(db, s))
	}
	if len(steps) == 0 && p.repair() != nil {
		SubmitOnlineWork(db, onlineUpgradeWork, p.drainRepair)
	}
}

// work is the unit of online work of one backfill or held migration: one
// chunk, or the held migration whole, per background-writer turn. It reports
// done when the step is recorded and when the step cannot continue now;
// whoever unblocks it (the index builder, the snapshot copy, the step it
// waited for) queues it again, so it never spins. An error undoes the turn
// with its transaction and leaves the step unrecorded for the queue to retry.
func (p *onlineUpgrade) work(db *sql.DB, s *onlineStep) OnlineStep {
	name := migrationName(s.m)
	return func(ctx context.Context, tx *sql.Tx) (bool, error) {
		p.mu.Lock()
		waits := p.gate.snapshotFenced() || !s.runnable()
		p.mu.Unlock()
		if waits {
			return true, nil
		}
		// A step is finished only once its receipt is committed, which this
		// transaction can see and the previous one could not promise.
		applied, err := migrationApplied(ctx, tx, s.m)
		if err != nil {
			return false, fmt.Errorf("migration %s: %w", name, err)
		}
		if applied {
			p.finish(s)
			// The steps that waited for this one, and its repair, can start.
			p.resume(db)
			return true, nil
		}
		p.setWorking(name)
		if s.kind == onlineHeld {
			if err := applySQLiteMigration(ctx, tx, s.m); err != nil {
				return false, fmt.Errorf("migration %s: %w", name, err)
			}
			if _, err := tx.ExecContext(ctx, `DELETE FROM schema_migration_progress WHERE component=? AND version=?`,
				s.m.component, s.m.version); err != nil {
				return false, fmt.Errorf("migration %s: %w", name, err)
			}
			return false, nil
		}
		parked, err := p.chunk(ctx, tx, s)
		if err != nil {
			return false, fmt.Errorf("migration %s: %w", name, err)
		}
		if parked {
			// With this step waiting for its index the repairs may be next.
			p.resume(db)
		}
		return parked, nil
	}
}

// chunk runs one chunk of a backfill inside the caller's transaction and
// counts the rows it changed. A chunk that asks for an index is undone and
// parked until the index builder has built it.
func (p *onlineUpgrade) chunk(ctx context.Context, tx *sql.Tx, s *onlineStep) (parked bool, err error) {
	var before, after int64
	if err := tx.QueryRowContext(ctx, `SELECT total_changes()`).Scan(&before); err != nil {
		return false, err
	}
	if _, err := tx.ExecContext(ctx, `SAVEPOINT online_chunk`); err != nil {
		return false, err
	}
	_, err = migrateSQLiteChunkTx(context.WithValue(ctx, onlineIndexKey{}, true), tx, s.m, true)
	var want *indexWanted
	if errors.As(err, &want) {
		if _, err := tx.ExecContext(ctx, `ROLLBACK TO online_chunk`); err != nil {
			return false, err
		}
		if _, err := tx.ExecContext(ctx, `RELEASE online_chunk`); err != nil {
			return false, err
		}
		p.mu.Lock()
		index := want.index
		s.want = &index
		p.mu.Unlock()
		return true, nil
	}
	if err != nil {
		return false, err
	}
	if _, err := tx.ExecContext(ctx, `RELEASE online_chunk`); err != nil {
		return false, err
	}
	if err := tx.QueryRowContext(ctx, `SELECT total_changes()`).Scan(&after); err != nil {
		return false, err
	}
	p.mu.Lock()
	s.chunks++
	s.maxRows = max(s.maxRows, after-before)
	p.mu.Unlock()
	return false, nil
}

// repair is the first repair queue that can be drained now.
func (p *onlineUpgrade) repair() *onlineRepair {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.gate.snapshotFenced() {
		return nil
	}
	for _, r := range p.repairs {
		if !r.drained && (r.after == nil || r.after.finished) {
			return r
		}
	}
	return nil
}

// drainRepair is the unit of online work of the repairs: one batch per
// background-writer turn. It reports done when no repair can run now, which
// includes while a backfill or a held migration can; resume queues it again.
func (p *onlineUpgrade) drainRepair(ctx context.Context, tx *sql.Tx) (bool, error) {
	for {
		if len(p.startable()) != 0 {
			return true, nil
		}
		r := p.repair()
		if r == nil {
			return true, nil
		}
		name := migrationName(r.m)
		var pending bool
		if err := tx.QueryRowContext(ctx, r.m.sqliteRepair.pendingSQL).Scan(&pending); err != nil {
			return false, fmt.Errorf("migration %s repair: %w", name, err)
		}
		// The probe is the truth. A batch that reported the queue drained
		// while the probe still finds work must not turn into a busy loop.
		if !pending || r.claimed {
			p.mu.Lock()
			r.drained = true
			if p.working == name {
				p.working = ""
			}
			p.mu.Unlock()
			if pending {
				p.log.Warn("store: a repair reported its queue drained with work left; it runs again at the next start",
					"migration", name)
			}
			continue
		}
		p.setWorking(name)
		done, err := r.m.sqliteRepair.batch(ctx, tx)
		if err != nil {
			return false, fmt.Errorf("migration %s repair: %w", name, err)
		}
		p.mu.Lock()
		r.claimed = done
		p.mu.Unlock()
		return false, nil
	}
}

// yieldingWrite runs one long statement as a background writer that a queued
// foreground writer interrupts. The interrupted statement rolls back whole.
func yieldingWrite(ctx context.Context, db *sql.DB, write func(context.Context) error) error {
	release, err := BackgroundWrite(ctx, db)
	if err != nil {
		return err
	}
	defer release()
	build, cancel := context.WithCancelCause(WithSQLiteBackgroundWriter(ctx))
	defer cancel(nil)
	build = context.WithValue(build, sqliteYieldIndexKey{}, cancel)
	if err := write(build); err != nil {
		if cause := context.Cause(build); cause != nil {
			return cause
		}
		return err
	}
	return nil
}

// nextIndex is the next piece of index work: an index a backfill is waiting
// for, or the first index-only migration whose prerequisites are finished. A
// step whose last build failed is passed over until now reaches its retry
// time, unless all is set.
func (p *onlineUpgrade) nextIndex(now time.Time, all bool) (*onlineStep, *SQLiteIndex) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.gate.snapshotFenced() {
		return nil, nil
	}
	due := func(s *onlineStep) bool { return all || !s.retryAt.After(now) }
	for _, s := range p.steps {
		if !s.finished && s.want != nil && due(s) {
			return s, s.want
		}
	}
	for _, s := range p.steps {
		if !s.finished && s.kind == onlineIndexes && s.ready() && due(s) {
			return s, nil
		}
	}
	return nil, nil
}

// OnlineIndexPending reports whether db's upgrade has an index it is ready
// to build, including one whose last build failed and waits for its retry.
func OnlineIndexPending(ctx context.Context, db *sql.DB) bool {
	p := onlineUpgradeOf(ctx, db)
	if p == nil {
		return false
	}
	s, _ := p.nextIndex(time.Time{}, true)
	return s != nil
}

// OnlineIndexDue reports whether BuildOnlineIndexes has an index to build
// now: one db's upgrade is ready for that is not waiting out a failed build.
func OnlineIndexDue(ctx context.Context, db *sql.DB) bool {
	p := onlineUpgradeOf(ctx, db)
	if p == nil {
		return false
	}
	s, _ := p.nextIndex(time.Now(), false)
	return s != nil
}

// BuildOnlineIndexes builds the indexes db's upgrade is ready for, each in
// its own writer turn together with its statistics. A queued foreground
// writer interrupts the index being built, which returns ErrWriteGateBusy;
// indexes already committed stay. It returns nil when no index is due,
// including when the rest wait for a backfill.
//
// A build that fails is not an interruption. Its migration stays unrecorded
// and waits as failed online work does (onlineRetryDelay) for a later call.
// This call still builds what the other migrations are ready for, and then
// returns what failed.
func BuildOnlineIndexes(ctx context.Context, db *sql.DB) error {
	return buildOnlineIndexes(ctx, db, false)
}

// writeInterrupted reports whether err ended a background write without
// saying anything about the work: a foreground writer took the turn, or the
// caller gave up.
func writeInterrupted(err error) bool {
	return errors.Is(err, ErrWriteGateBusy) || errors.Is(err, context.Canceled)
}

// indexBuildInterrupted reports whether err ended an index build without
// saying anything about the index.
func indexBuildInterrupted(ctx context.Context, err error) bool {
	return ctx.Err() != nil || writeInterrupted(err)
}

// buildOnlineIndexes is BuildOnlineIndexes. With all it also builds what
// waits out a failed build, and returns at the first failure: that is for a
// caller that finishes the upgrade itself and wants to know now.
func buildOnlineIndexes(ctx context.Context, db *sql.DB, all bool) error {
	p := onlineUpgradeOf(ctx, db)
	if p == nil {
		return nil
	}
	var failed []*onlineStep
	causes := map[*onlineStep]error{}
	failures := func() error {
		errs := make([]error, len(failed))
		for i, s := range failed {
			errs[i] = causes[s]
		}
		return errors.Join(errs...)
	}
	for {
		if err := ctx.Err(); err != nil {
			if len(failed) != 0 {
				return failures()
			}
			return err
		}
		s, wanted := p.nextIndex(time.Now(), all)
		if s == nil {
			return failures()
		}
		name := migrationName(s.m)
		p.setWorking(name)
		var err error
		if wanted != nil {
			err = p.buildWanted(ctx, db, s, *wanted)
		} else {
			err = p.buildIndexStep(ctx, db, s)
		}
		if err == nil {
			if _, was := causes[s]; was {
				delete(causes, s)
				failed = slices.DeleteFunc(failed, func(other *onlineStep) bool { return other == s })
			}
			// What waited for this index, or for this migration, can start.
			p.resume(db)
			continue
		}
		if indexBuildInterrupted(ctx, err) {
			// Nothing is wrong with the index. A failure from earlier in
			// this call is still what the caller has to hear about.
			if len(failed) != 0 {
				return failures()
			}
			return err
		}
		err = fmt.Errorf("migration %s: %w", name, err)
		p.indexFailed(s, err)
		if all {
			return err
		}
		if _, was := causes[s]; !was {
			failed = append(failed, s)
		}
		causes[s] = err
	}
}

// indexFailed notes that an index build of s failed. Its next build waits as
// failed online work does.
func (p *onlineUpgrade) indexFailed(s *onlineStep, err error) {
	p.mu.Lock()
	s.failures++
	s.failure = err.Error()
	s.retryAt = time.Now().Add(onlineRetryDelay(s.failures))
	p.mu.Unlock()
}

// indexBuilt notes that an index build of s succeeded, which ends a run of
// failures as a successful turn of online work does.
func (p *onlineUpgrade) indexBuilt(s *onlineStep) {
	p.mu.Lock()
	s.failures, s.failure, s.retryAt = 0, "", time.Time{}
	p.mu.Unlock()
}

// buildWanted builds the index a backfill of s asked for and lets it
// continue.
func (p *onlineUpgrade) buildWanted(ctx context.Context, db *sql.DB, s *onlineStep, wanted SQLiteIndex) error {
	exists, err := sqliteIndexExists(ctx, db, wanted.Name)
	if err != nil {
		return err
	}
	if !exists {
		if err := buildDeferredSQLiteIndex(ctx, db, wanted); err != nil {
			return err
		}
	}
	p.mu.Lock()
	s.want = nil
	s.failures, s.failure, s.retryAt = 0, "", time.Time{}
	p.mu.Unlock()
	return nil
}

// buildIndexStep builds what is left of an index-only migration and records
// it. The schema is its cursor (indexOpsDone), read again before every
// statement, so a restart, an interruption and a failure all continue from
// what the database holds, and no statement runs once an index that is not
// the migration's has one of its names.
func (p *onlineUpgrade) buildIndexStep(ctx context.Context, db *sql.DB, s *onlineStep) error {
	last := -1
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		done, err := indexOpsDone(ctx, db, s.ops)
		if err != nil {
			return err
		}
		next := slices.Index(done, false)
		if next < 0 {
			if err := recordIndexStep(ctx, db, s); err != nil {
				return err
			}
			p.finish(s)
			return nil
		}
		op := s.ops[next]
		if next == last {
			// The statement ran and the schema does not show it. Running it
			// again would not end.
			return fmt.Errorf("index %s is unchanged by the statement that should have changed it", op.name)
		}
		last = next
		if op.drop {
			// Dropping an index frees every page it holds.
			err = yieldingWrite(ctx, db, func(build context.Context) error {
				_, err := db.ExecContext(build, op.sql)
				return err
			})
		} else {
			err = buildDeferredSQLiteIndex(ctx, db, SQLiteIndex{Name: op.name, DDL: op.sql})
		}
		if err != nil {
			return err
		}
		p.indexBuilt(s)
	}
}

// recordIndexStep writes the receipt of an index-only migration. It reads
// the schema again in the transaction that writes it, so the receipt commits
// only beside every index the migration creates and without those it drops.
func recordIndexStep(ctx context.Context, db *sql.DB, s *onlineStep) error {
	return RunBackgroundTx(ctx, db, func(tx *sql.Tx) error {
		done, err := indexOpsDone(ctx, tx, s.ops)
		if err != nil {
			return err
		}
		if at := slices.Index(done, false); at >= 0 {
			return fmt.Errorf("index %s changed while the migration was being recorded", s.ops[at].name)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO schema_migrations(component,version) VALUES(?,?)
			ON CONFLICT(component,version) DO NOTHING`, s.m.component, s.m.version); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `DELETE FROM schema_migration_progress WHERE component=? AND version=?`,
			s.m.component, s.m.version)
		return err
	})
}

// buildsIndex reports whether the unfinished part of the upgrade creates
// the index name.
func (p *onlineUpgrade) buildsIndex(name string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, s := range p.steps {
		if s.finished {
			continue
		}
		if s.want != nil && s.want.Name == name {
			return true
		}
		for _, op := range s.ops {
			if !op.drop && op.name == name {
				return true
			}
		}
	}
	return false
}

// BuildSQLiteMigrationIndex is how a chunked migration creates an index on
// a table that already holds rows. Offline it runs the DDL in the chunk's
// transaction. In an online upgrade the chunk is undone and runs again once
// the index exists, because the build must be one interruptible writer turn
// of its own; the chunk must therefore ask before it writes anything it
// cannot repeat, and never in its first chunk. Return the error unchanged.
func BuildSQLiteMigrationIndex(ctx context.Context, tx *sql.Tx, index SQLiteIndex) error {
	exists, err := sqliteIndexExists(ctx, tx, index.Name)
	if err != nil || exists {
		return err
	}
	if ctx.Value(onlineIndexKey{}) != nil {
		return &indexWanted{index: index}
	}
	_, err = tx.ExecContext(ctx, index.DDL)
	return err
}

// OnlineUpgradeStatus describes the part of an upgrade that finishes after
// the server listens.
type OnlineUpgradeStatus struct {
	// Steps is how many migrations this start deferred; Done how many of
	// them are complete.
	Steps, Done int
	// Working names the migration being worked on, "" between steps.
	Working string
	// Snapshot is set while the copy of the database from before the upgrade
	// is still being written. Backfills wait for it.
	Snapshot bool
	// Failed lists what failed at its last attempt, one "component/version:
	// cause" each. Those migrations are not recorded and are tried again for
	// as long as the server runs; one leaves the list when an attempt of it
	// succeeds.
	Failed []string
}

// Pending reports whether background upgrade work remains. A migration that
// failed remains: PostgreSQL may list one it could not count among the steps.
func (s OnlineUpgradeStatus) Pending() bool {
	return s.Snapshot || s.Done < s.Steps || len(s.Failed) != 0
}

// OnlineUpgrade reports the progress of db's online upgrade. The zero value
// means nothing was deferred, as on PostgreSQL, whose deferred work is
// reported by RunDeferredPostgresIndexes.
func OnlineUpgrade(ctx context.Context, db *sql.DB) OnlineUpgradeStatus {
	gate := gateOfDB(ctx, db)
	if gate == nil {
		return OnlineUpgradeStatus{}
	}
	status := OnlineUpgradeStatus{Snapshot: gate.snapshotFenced()}
	p := gate.online.Load()
	if p == nil {
		return status
	}
	// An index build keeps its failure with its step. The chunks and held
	// migrations fail in the online work queue, which keeps theirs. A turn
	// that only lost the writer to a client is not a failure of its step.
	type unfinished struct{ name, failure, work string }
	var steps []unfinished
	repairing := false
	p.mu.Lock()
	status.Steps, status.Working = len(p.steps), p.working
	for _, s := range p.steps {
		if s.finished {
			status.Done++
			continue
		}
		step := unfinished{name: migrationName(s.m), failure: s.failure}
		if s.kind != onlineIndexes {
			step.work = stepWorkKey(s)
		}
		steps = append(steps, step)
	}
	for _, r := range p.repairs {
		status.Steps++
		if r.drained {
			status.Done++
		} else {
			repairing = true
		}
	}
	p.mu.Unlock()
	for _, step := range steps {
		failure := step.failure
		if failure == "" && step.work != "" {
			if err := onlineFailure(db, step.work); err != nil && !writeInterrupted(err) {
				failure = err.Error()
			}
		}
		if failure != "" {
			status.Failed = append(status.Failed, step.name+": "+strings.TrimPrefix(failure, "migration "+step.name+": "))
		}
	}
	if repairing {
		if err := onlineFailure(db, onlineUpgradeWork); err != nil && !writeInterrupted(err) {
			status.Failed = append(status.Failed, strings.TrimPrefix(err.Error(), "migration "))
		}
	}
	return status
}

// OnlineBackfill is what one deferred backfill did since the database opened.
type OnlineBackfill struct {
	Migration string
	// Chunks is how many chunks committed; MaxRows the most rows one of
	// them changed, the bound on how long a chunk holds the writer.
	Chunks   int
	MaxRows  int64
	Finished bool
}

// OnlineBackfills lists the backfills of db's online upgrade in plan order.
func OnlineBackfills(ctx context.Context, db *sql.DB) []OnlineBackfill {
	p := onlineUpgradeOf(ctx, db)
	if p == nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []OnlineBackfill
	for _, s := range p.steps {
		if s.kind == onlineBackfill {
			out = append(out, OnlineBackfill{Migration: migrationName(s.m), Chunks: s.chunks, MaxRows: s.maxRows, Finished: s.finished})
		}
	}
	return out
}

// FinishOnlineUpgrade completes everything db's online upgrade deferred, in
// the caller: the snapshot copy, every backfill and every index. Tests and
// offline tools use it. A server never does; its own loops do the same work
// between requests. It does not wait out a failure: it tries what failed
// again at once and returns the first failure of this call, which leaves the
// migration unrecorded and the upgrade pending.
func FinishOnlineUpgrade(ctx context.Context, db *sql.DB) error {
	for {
		if err := FinishUpgradeSnapshot(ctx, db); err != nil {
			return err
		}
		p := onlineUpgradeOf(ctx, db)
		if p == nil {
			return nil
		}
		p.resume(db)
		if err := DrainOnlineWork(ctx, db); err != nil {
			return err
		}
		if err := buildOnlineIndexes(ctx, db, true); err != nil {
			return err
		}
		if len(p.startable()) == 0 && p.repair() == nil {
			if s, _ := p.nextIndex(time.Time{}, true); s == nil {
				if status := OnlineUpgrade(ctx, db); status.Pending() {
					return fmt.Errorf("store: online upgrade cannot make progress with %d of %d steps done", status.Done, status.Steps)
				}
				return nil
			}
		}
	}
}

type appliedKey struct {
	db        weak.Pointer[sql.DB]
	component string
	version   int
}

var appliedCache sync.Map // appliedKey -> struct{}

// Applied reports whether db has recorded the migration. An online upgrade
// records a deferred migration when its background work is complete, so a
// reader of what the migration builds asks here before relying on it. Yes is
// remembered; no costs one primary-key probe.
func Applied(ctx context.Context, db *sql.DB, component string, version int) (bool, error) {
	key := appliedKey{weak.Make(db), component, version}
	if _, ok := appliedCache.Load(key); ok {
		return true, nil
	}
	var applied bool
	err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE component=? AND version=?)`,
		component, version).Scan(&applied)
	if err != nil || !applied {
		return false, err
	}
	appliedCache.Store(key, struct{}{})
	return true, nil
}

var missingIndexError = regexp.MustCompile(`no such index: "?([A-Za-z_][A-Za-z_0-9]*)`)

// withoutPendingHint removes an INDEXED BY that names an index the running
// upgrade has not built yet. The hint only chooses a plan, so the statement
// returns the same rows without it. Any other missing index stays an error.
func (g *writeGate) withoutPendingHint(query string, err error) (string, bool) {
	if g == nil || err == nil {
		return "", false
	}
	p := g.online.Load()
	if p == nil {
		return "", false
	}
	match := missingIndexError.FindStringSubmatch(err.Error())
	if match == nil || !p.buildsIndex(match[1]) {
		return "", false
	}
	hint, compileErr := regexp.Compile(`(?i)\s+INDEXED\s+BY\s+"?` + regexp.QuoteMeta(match[1]) + `"?([^A-Za-z_0-9"]|$)`)
	if compileErr != nil {
		return "", false
	}
	stripped := hint.ReplaceAllString(query, " $1")
	return stripped, stripped != query
}

package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// Rebuilding a large derived table beside itself.
//
// An index-only migration on a large WITHOUT ROWID table can be registered
// to swap the table instead of indexing it in place (RegisterSQLiteIndexSwap).
// Building the index in place holds the writer for the whole build, about
// as long as the table is large: for catalog_person_title_rank, 3.3 million
// rows at 540,000 titles. The swap holds it for bounded steps only, each a
// turn of the migration's unit of online work:
//
//  1. One turn creates <table>_swap with the indexes the migration leaves
//     the table with, and AFTER INSERT, UPDATE and DELETE triggers on the
//     table that keep it current.
//  2. Turns of swapBatch rows copy the table into it in primary-key order.
//     The cursor is the migration's row in schema_migration_progress.
//  3. Its statistics are taken from a copy outside the writer
//     (analyzeTable). Then one short transaction drops the triggers, renames
//     the table to <table>_retired and <table>_swap to the table, with
//     legacy_alter_table off, and puts back the views and triggers on other
//     tables that the first rename pointed at <table>_retired.
//  4. Turns of swapBatch rows empty <table>_retired, and the last drops it.
//
// The schema says which of these comes next, so a restart continues where
// the last turn committed. The table holds about twice its rows until step
// 4 is done. An offline upgrade drops what an unfinished swap left and
// applies the migration as written. The swap never edits sqlite_schema.

// swapBatch is the most rows one copy or retire turn moves; ChunkRows
// paces it.
const swapBatch = 5000

var indexSwaps = map[migrationVersion]bool{} // guarded by regMu

// RegisterSQLiteIndexSwap lets an online upgrade apply the index-only
// migration component/version by rebuilding its table beside itself. Only a
// WITHOUT ROWID table that nothing else refers to, with no triggers of its
// own and with no named index the migration keeps, is swapped; any other
// table, and any table of at most analyzeCopyRows rows, is indexed in place.
func RegisterSQLiteIndexSwap(component string, version int) {
	regMu.Lock()
	defer regMu.Unlock()
	for _, m := range migrations {
		if m.component == component && m.version == version {
			indexSwaps[migrationVersion{component, version}] = true
			return
		}
	}
	panic(fmt.Sprintf("store: index swap registered for unknown migration %s/%d", component, version))
}

func isIndexSwap(m migration) bool {
	regMu.Lock()
	defer regMu.Unlock()
	return indexSwaps[migrationVersion{m.component, m.version}]
}

// swapTarget is the table an index-only migration registered to swap builds
// on, "" for any other migration.
func swapTarget(m migration, ops []onlineIndexOp) string {
	if !isIndexSwap(m) {
		return ""
	}
	table := ""
	for _, op := range ops {
		if op.drop {
			continue
		}
		if table != "" && !strings.EqualFold(table, op.table) {
			return ""
		}
		table = op.table
	}
	return table
}

type tableSwap struct {
	table, swap, retired string
	triggers             [3]string
}

func newTableSwap(table string) tableSwap {
	return tableSwap{
		table: table, swap: table + "_swap", retired: table + "_retired",
		triggers: [3]string{table + "_swap_insert", table + "_swap_update", table + "_swap_delete"},
	}
}

func sqliteTableExists(ctx context.Context, q queryer, name string) (bool, error) {
	var exists bool
	err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM main.sqlite_schema WHERE type='table' AND name=?)`, name).Scan(&exists)
	return exists, err
}

// swapTurn runs the next step of the swap of s's table, if it has one. It
// reports handled false when the step is to continue as an ordinary
// index-only migration: the swap is finished, or the table is not one to
// swap.
func (p *onlineUpgrade) swapTurn(ctx context.Context, db *sql.DB, s *onlineStep, table string) (handled bool, err error) {
	w := newTableSwap(table)
	retired, err := sqliteTableExists(ctx, db, w.retired)
	if err != nil {
		return false, err
	}
	if retired {
		return true, retireBatch(ctx, db, w.retired)
	}
	if copying, err := sqliteTableExists(ctx, db, w.swap); err != nil || copying {
		if err != nil {
			return false, err
		}
		return true, w.copyOrSwap(ctx, db, s.m)
	}
	done, err := indexOpsDone(ctx, db, s.ops)
	if err != nil || !slicesAll(done) {
		if err != nil {
			return false, err
		}
		ok, err := w.eligible(ctx, db, s.ops, done)
		if err != nil || !ok {
			return false, err
		}
		return true, w.begin(ctx, db, s.m, s.ops)
	}
	return false, nil
}

func slicesAll(done []bool) bool {
	for _, d := range done {
		if !d {
			return false
		}
	}
	return true
}

// eligible reports whether the table is one to swap: large, WITHOUT ROWID,
// with a primary key of integers or text, referred to by nothing that a
// rename would rewrite into the retired table for good (another table's
// definition), without triggers of its own, and with every index but its
// primary key dropped by the migration. None of the migration's statements
// may have run yet.
func (w tableSwap) eligible(ctx context.Context, db *sql.DB, ops []onlineIndexOp, done []bool) (bool, error) {
	for i, op := range ops {
		if done[i] && !op.drop {
			return false, nil
		}
	}
	var withoutRowid int
	err := db.QueryRowContext(ctx, `SELECT wr FROM pragma_table_list WHERE schema='main' AND name=? AND type='table'`, w.table).Scan(&withoutRowid)
	if errors.Is(err, sql.ErrNoRows) || withoutRowid == 0 {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var rows int64
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM (SELECT 1 FROM `+quoteIdent(w.table)+` LIMIT ?)`, analyzeCopyRows+1).Scan(&rows); err != nil {
		return false, err
	}
	if rows <= analyzeCopyRows {
		return false, nil
	}
	keys, err := w.primaryKey(ctx, db)
	if err != nil || keys == nil {
		return false, err
	}
	dropped := map[string]bool{}
	for _, op := range ops {
		if op.drop {
			dropped[strings.ToLower(op.name)] = true
		}
	}
	indexes, err := db.QueryContext(ctx, `SELECT name, origin FROM pragma_index_list(?)`, w.table)
	if err != nil {
		return false, err
	}
	keep := false
	for indexes.Next() {
		var name, origin string
		if err := indexes.Scan(&name, &origin); err != nil {
			indexes.Close()
			return false, err
		}
		keep = keep || (origin != "pk" && !dropped[strings.ToLower(name)])
	}
	indexes.Close()
	if err := indexes.Err(); err != nil || keep {
		return false, err
	}
	rowsOf, err := db.QueryContext(ctx, `SELECT type, tbl_name, COALESCE(sql,'') FROM main.sqlite_schema WHERE type IN ('table','trigger') AND name<>?`, w.table)
	if err != nil {
		return false, err
	}
	defer rowsOf.Close()
	for rowsOf.Next() {
		var kind, on, statement string
		if err := rowsOf.Scan(&kind, &on, &statement); err != nil {
			return false, err
		}
		switch {
		case kind == "trigger" && strings.EqualFold(on, w.table):
			return false, nil
		case kind == "table" && mentionsIdentifier(strings.ToLower(statement), strings.ToLower(w.table)):
			return false, nil
		}
	}
	return true, rowsOf.Err()
}

// primaryKey lists the quoted primary key columns in key order, nil when one
// of them is not stored as an integer or text: the copy cursor holds their
// values as JSON, which keeps those exactly.
func (w tableSwap) primaryKey(ctx context.Context, q queryer) ([]string, error) {
	rows, err := q.QueryContext(ctx, `SELECT name, upper(type) FROM pragma_table_info(?) WHERE pk>0 ORDER BY pk`, w.table)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var keys []string
	for rows.Next() {
		var name, typ string
		if err := rows.Scan(&name, &typ); err != nil {
			return nil, err
		}
		if !strings.Contains(typ, "INT") && !strings.Contains(typ, "TEXT") && !strings.Contains(typ, "CHAR") {
			return nil, rows.Err()
		}
		keys = append(keys, quoteIdent(name))
	}
	return keys, rows.Err()
}

func (w tableSwap) columns(ctx context.Context, q queryer) ([]string, error) {
	rows, err := q.QueryContext(ctx, `SELECT name FROM pragma_table_xinfo(?) WHERE hidden=0`, w.table)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var cols []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		cols = append(cols, quoteIdent(name))
	}
	return cols, rows.Err()
}

var createTableName = regexp.MustCompile(`(?is)^(CREATE\s+TABLE\s+)("[^"]+"|[A-Za-z_][A-Za-z_0-9]*)`)

// begin creates the copy with the indexes the migration leaves, and the
// triggers that keep it current, in one turn. Both are empty, so the turn
// is short.
func (w tableSwap) begin(ctx context.Context, db *sql.DB, m migration, ops []onlineIndexOp) error {
	_, err := runOnlineStep(ctx, db, func(ctx context.Context, tx *sql.Tx) (bool, error) {
		var create string
		if err := tx.QueryRowContext(ctx, `SELECT sql FROM main.sqlite_schema WHERE type='table' AND name=?`, w.table).Scan(&create); err != nil {
			return false, err
		}
		match := createTableName.FindStringSubmatchIndex(create)
		if match == nil {
			return false, fmt.Errorf("the definition of %s is not a CREATE TABLE", w.table)
		}
		statements := []string{create[:match[4]] + w.swap + create[match[5]:]}
		for _, op := range ops {
			if op.drop {
				continue
			}
			ddl, err := indexOnTable(op, w.swap)
			if err != nil {
				return false, err
			}
			statements = append(statements, ddl)
		}
		keys, err := w.primaryKey(ctx, tx)
		if err != nil {
			return false, err
		}
		cols, err := w.columns(ctx, tx)
		if err != nil {
			return false, err
		}
		statements = append(statements, w.syncTriggers(keys, cols)...)
		for _, statement := range statements {
			if _, err := tx.ExecContext(ctx, statement); err != nil {
				return false, fmt.Errorf("%.60s: %w", statement, err)
			}
		}
		return true, setSwapCursor(ctx, tx, m, "swap")
	})
	return err
}

// indexOnTable is the CREATE INDEX of op built on table instead of op's own,
// written as the migration writes it but for the table's name. The swap's
// rename turns it into the statement an offline upgrade stores.
func indexOnTable(op onlineIndexOp, table string) (string, error) {
	match := onlineCreateIndex.FindStringSubmatch(op.sql)
	if match == nil {
		return "", fmt.Errorf("index %s is not a plain CREATE INDEX", op.name)
	}
	on := regexp.MustCompile(`(?is)^ON\s+("?)` + regexp.QuoteMeta(op.table) + `("?)`).FindStringSubmatchIndex(match[3])
	if on == nil {
		return "", fmt.Errorf("index %s is not built on %s", op.name, op.table)
	}
	rest := match[3]
	return "CREATE INDEX " + op.name + " " + rest[:on[2]] + table + rest[on[5]:], nil
}

// syncTriggers keep the copy equal to the table while it is filled. A row is
// removed from the copy before it is written again, so no conflict policy of
// the statement that fired them can keep an old row.
func (w tableSwap) syncTriggers(keys, cols []string) []string {
	key := "(" + strings.Join(keys, ",") + ")"
	row := func(prefix string, names []string) string {
		out := make([]string, len(names))
		for i, n := range names {
			out[i] = prefix + "." + n
		}
		return "(" + strings.Join(out, ",") + ")"
	}
	into := quoteIdent(w.swap)
	insert := `DELETE FROM ` + into + ` WHERE ` + key + `=` + row("new", keys) + `;
	INSERT INTO ` + into + `(` + strings.Join(cols, ",") + `) VALUES ` + row("new", cols) + `;`
	return []string{
		`CREATE TRIGGER ` + quoteIdent(w.triggers[0]) + ` AFTER INSERT ON ` + quoteIdent(w.table) + ` BEGIN
	` + insert + `
END`,
		`CREATE TRIGGER ` + quoteIdent(w.triggers[1]) + ` AFTER UPDATE ON ` + quoteIdent(w.table) + ` BEGIN
	DELETE FROM ` + into + ` WHERE ` + key + `=` + row("old", keys) + `;
	` + insert + `
END`,
		`CREATE TRIGGER ` + quoteIdent(w.triggers[2]) + ` AFTER DELETE ON ` + quoteIdent(w.table) + ` BEGIN
	DELETE FROM ` + into + ` WHERE ` + key + `=` + row("old", keys) + `;
END`,
	}
}

func setSwapCursor(ctx context.Context, tx *sql.Tx, m migration, cursor string) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO schema_migration_progress(component,version,cursor) VALUES(?,?,?)
		ON CONFLICT(component,version) DO UPDATE SET cursor=excluded.cursor`, m.component, m.version, cursor)
	return err
}

const swapCopied = "swap copied"

// copyOrSwap copies the next batch, or, once the copy has every row, takes
// the copy's statistics and swaps the two tables.
func (w tableSwap) copyOrSwap(ctx context.Context, db *sql.DB, m migration) error {
	var cursor string
	err := db.QueryRowContext(ctx, `SELECT cursor FROM schema_migration_progress WHERE component=? AND version=?`, m.component, m.version).Scan(&cursor)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if cursor == swapCopied {
		return w.exchange(ctx, db)
	}
	_, err = runOnlineStep(ctx, db, func(ctx context.Context, tx *sql.Tx) (bool, error) {
		keys, err := w.primaryKey(ctx, tx)
		if err != nil {
			return false, err
		}
		if keys == nil {
			return false, fmt.Errorf("the primary key of %s changed during its swap", w.table)
		}
		cols, err := w.columns(ctx, tx)
		if err != nil {
			return false, err
		}
		key := "(" + strings.Join(keys, ",") + ")"
		after, args := "", []any(nil)
		if from, ok := strings.CutPrefix(cursor, "swap "); ok {
			after, args = ` WHERE `+key+`>`+jsonTuple(len(keys)), repeatArg(from, len(keys))
		}
		from := quoteIdent(w.table)
		var last sql.NullString
		err = tx.QueryRowContext(ctx, `SELECT json_array(`+strings.Join(keys, ",")+`) FROM `+from+after+
			` ORDER BY `+strings.Join(keys, ",")+` LIMIT 1 OFFSET ?`, append(args, ChunkRows(ctx, swapBatch)-1)...).Scan(&last)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return false, err
		}
		upTo, bound := after, args
		if last.Valid {
			if upTo == "" {
				upTo = ` WHERE `
			} else {
				upTo += ` AND `
			}
			upTo += key + `<=` + jsonTuple(len(keys))
			bound = append(append([]any(nil), args...), repeatArg(last.String, len(keys))...)
		}
		// A row the triggers already copied is the same row: the table is
		// what is true now, and the copy takes it again.
		names := strings.Join(cols, ",")
		if _, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO `+quoteIdent(w.swap)+`(`+names+`) SELECT `+names+` FROM `+from+upTo, bound...); err != nil {
			return false, err
		}
		next := swapCopied
		if last.Valid {
			next = "swap " + last.String
		}
		return true, setSwapCursor(ctx, tx, m, next)
	})
	return err
}

func jsonTuple(n int) string {
	parts := make([]string, n)
	for i := range parts {
		parts[i] = fmt.Sprintf("json_extract(?,'$[%d]')", i)
	}
	return "(" + strings.Join(parts, ",") + ")"
}

func repeatArg(v any, n int) []any {
	out := make([]any, n)
	for i := range out {
		out[i] = v
	}
	return out
}

// exchange gives the copy statistics from every row, read outside the
// writer, and swaps the tables in one short transaction.
func (w tableSwap) exchange(ctx context.Context, db *sql.DB) error {
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	_, _, err = analyzeTable(ctx, conn, w.swap)
	conn.Close()
	if err != nil {
		return fmt.Errorf("statistics of %s: %w", w.swap, err)
	}
	_, err = runOnlineStep(ctx, db, func(ctx context.Context, tx *sql.Tx) (bool, error) {
		return true, w.exchangeTx(ctx, tx)
	})
	return err
}

type schemaObject struct{ kind, name, sql string }

func (w tableSwap) exchangeTx(ctx context.Context, tx *sql.Tx) (err error) {
	stats, err := w.copyStats(ctx, tx)
	if err != nil {
		return err
	}
	// A rename with legacy_alter_table off points every view and trigger
	// that names the table at its new name. Those on other tables must
	// keep naming the table, so they are put back as they were written.
	rows, err := tx.QueryContext(ctx, `SELECT type, name, sql FROM main.sqlite_schema
		WHERE type IN ('view','trigger') AND sql IS NOT NULL AND tbl_name NOT IN (?,?) ORDER BY type='trigger', rowid`, w.table, w.swap)
	if err != nil {
		return err
	}
	var dependents []schemaObject
	for rows.Next() {
		var o schemaObject
		if err := rows.Scan(&o.kind, &o.name, &o.sql); err != nil {
			rows.Close()
			return err
		}
		if mentionsIdentifier(strings.ToLower(o.sql), strings.ToLower(w.table)) {
			dependents = append(dependents, o)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	var legacy int
	if err := tx.QueryRowContext(ctx, `PRAGMA legacy_alter_table`).Scan(&legacy); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `PRAGMA legacy_alter_table=OFF`); err != nil {
		return err
	}
	defer func() {
		if _, rerr := tx.ExecContext(context.WithoutCancel(ctx), fmt.Sprintf(`PRAGMA legacy_alter_table=%d`, legacy)); err == nil {
			err = rerr
		}
	}()
	statements := make([]string, 0, 5+2*len(dependents))
	for _, trigger := range w.triggers {
		statements = append(statements, `DROP TRIGGER IF EXISTS `+quoteIdent(trigger))
	}
	statements = append(statements,
		`ALTER TABLE `+quoteIdent(w.table)+` RENAME TO `+quoteIdent(w.retired),
		`ALTER TABLE `+quoteIdent(w.swap)+` RENAME TO `+quoteIdent(w.table))
	for _, o := range dependents {
		statements = append(statements, `DROP `+strings.ToUpper(o.kind)+` IF EXISTS `+quoteIdent(o.name), o.sql)
	}
	for _, statement := range statements {
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			return fmt.Errorf("%.60s: %w", statement, err)
		}
	}
	return w.installSwapStats(ctx, tx, stats)
}

// copyStats is what ANALYZE recorded for the copy.
func (w tableSwap) copyStats(ctx context.Context, tx *sql.Tx) (statRows, error) {
	var out statRows
	var has1, has4 int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FILTER (WHERE name='sqlite_stat1'), COUNT(*) FILTER (WHERE name='sqlite_stat4') FROM main.sqlite_schema WHERE name IN ('sqlite_stat1','sqlite_stat4')`).Scan(&has1, &has4); err != nil || has1 == 0 {
		return out, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT idx, stat FROM sqlite_stat1 WHERE tbl=?`, w.swap)
	if err != nil {
		return out, err
	}
	for rows.Next() {
		var r [2]any
		if err := rows.Scan(&r[0], &r[1]); err != nil {
			rows.Close()
			return out, err
		}
		out.stat1 = append(out.stat1, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil || has4 == 0 {
		return out, err
	}
	rows, err = tx.QueryContext(ctx, `SELECT idx, neq, nlt, ndlt, sample FROM sqlite_stat4 WHERE tbl=?`, w.swap)
	if err != nil {
		return out, err
	}
	for rows.Next() {
		var r [5]any
		if err := rows.Scan(&r[0], &r[1], &r[2], &r[3], &r[4]); err != nil {
			rows.Close()
			return out, err
		}
		out.stat4 = append(out.stat4, r)
	}
	rows.Close()
	return out, rows.Err()
}

// installSwapStats files the copy's statistics under the table's name and
// the names its indexes have now, drops the retired table's, and reloads
// them on this connection; the others load them with the schema change.
func (w tableSwap) installSwapStats(ctx context.Context, tx *sql.Tx, stats statRows) error {
	if len(stats.stat1) == 0 {
		return nil
	}
	rename := func(idx any) any {
		name, ok := idx.(string)
		if !ok {
			return idx
		}
		if rest, ok := strings.CutPrefix(name, "sqlite_autoindex_"+w.swap+"_"); ok {
			return "sqlite_autoindex_" + w.table + "_" + rest
		}
		if name == w.swap {
			return w.table
		}
		return name
	}
	tables := []any{w.table, w.swap, w.retired}
	if _, err := tx.ExecContext(ctx, `DELETE FROM sqlite_stat1 WHERE tbl IN (?,?,?)`, tables...); err != nil {
		return err
	}
	for _, r := range stats.stat1 {
		if _, err := tx.ExecContext(ctx, `INSERT INTO sqlite_stat1(tbl, idx, stat) VALUES(?,?,?)`, w.table, rename(r[0]), r[1]); err != nil {
			return err
		}
	}
	if len(stats.stat4) != 0 {
		if _, err := tx.ExecContext(ctx, `DELETE FROM sqlite_stat4 WHERE tbl IN (?,?,?)`, tables...); err != nil {
			return err
		}
		for _, r := range stats.stat4 {
			if _, err := tx.ExecContext(ctx, `INSERT INTO sqlite_stat4(tbl, idx, neq, nlt, ndlt, sample) VALUES(?,?,?,?,?,?)`, w.table, rename(r[0]), r[1], r[2], r[3], r[4]); err != nil {
				return err
			}
		}
	}
	_, err := tx.ExecContext(ctx, `ANALYZE sqlite_schema`)
	return err
}

// retireBatch deletes the next batch of a table being retired, and drops it
// once it is empty: every turn is bounded, the last frees a few pages.
func retireBatch(ctx context.Context, db *sql.DB, table string) error {
	_, err := runOnlineStep(ctx, db, func(ctx context.Context, tx *sql.Tx) (bool, error) {
		var withoutRowid int
		if err := tx.QueryRowContext(ctx, `SELECT wr FROM pragma_table_list WHERE schema='main' AND name=?`, table).Scan(&withoutRowid); err != nil {
			return false, err
		}
		from := quoteIdent(table)
		key := "rowid"
		if withoutRowid != 0 {
			rows, err := tx.QueryContext(ctx, `SELECT name FROM pragma_table_info(?) WHERE pk>0 ORDER BY pk`, table)
			if err != nil {
				return false, err
			}
			var keys []string
			for rows.Next() {
				var name string
				if err := rows.Scan(&name); err != nil {
					rows.Close()
					return false, err
				}
				keys = append(keys, quoteIdent(name))
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				return false, err
			}
			key = strings.Join(keys, ",")
		}
		batch := ChunkRows(ctx, swapBatch)
		res, err := tx.ExecContext(ctx, `DELETE FROM `+from+` WHERE (`+key+`) IN (SELECT `+key+` FROM `+from+` LIMIT ?)`, batch)
		if err != nil {
			return false, err
		}
		if n, err := res.RowsAffected(); err != nil || n == int64(batch) {
			return false, err
		}
		var left bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM `+from+`)`).Scan(&left); err != nil || left {
			return false, err
		}
		_, err = tx.ExecContext(ctx, `DROP TABLE `+from)
		return true, err
	})
	return err
}

// dropUnfinishedSwap removes what an unfinished swap of m's table left, in
// the caller's transaction: an offline upgrade then applies m as written.
func dropUnfinishedSwap(ctx context.Context, tx *sql.Tx, m migration) error {
	table := swapTarget(m, onlineIndexOps(m))
	if table == "" {
		return nil
	}
	w := newTableSwap(table)
	for _, trigger := range w.triggers {
		if _, err := tx.ExecContext(ctx, `DROP TRIGGER IF EXISTS `+quoteIdent(trigger)); err != nil {
			return err
		}
	}
	for _, t := range []string{w.swap, w.retired} {
		if _, err := tx.ExecContext(ctx, `DROP TABLE IF EXISTS `+quoteIdent(t)); err != nil {
			return err
		}
	}
	return nil
}

const swapLeftovers = "index swap leftovers"

func init() {
	RegisterOnlineSource(swapLeftovers, resumeSwapLeftovers)
}

// resumeSwapLeftovers queues the removal of what a swap left when its
// migration was recorded without it: by an older binary that indexed the
// table in place while a swap was under way. The copy's triggers would
// otherwise double every write to the table for good.
func resumeSwapLeftovers(ctx context.Context, db *sql.DB) error {
	if DialectOf(db) != SQLite {
		return nil
	}
	regMu.Lock()
	var swaps []migrationVersion
	for v := range indexSwaps {
		swaps = append(swaps, v)
	}
	regMu.Unlock()
	for _, v := range swaps {
		m, ok := registeredMigration(v)
		if !ok {
			continue
		}
		table := swapTarget(m, onlineIndexOps(m))
		if table == "" {
			continue
		}
		var recorded bool
		if err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE component=? AND version=?)`, v.component, v.version).Scan(&recorded); err != nil {
			return err
		}
		if !recorded {
			continue
		}
		w := newTableSwap(table)
		var left int
		if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM main.sqlite_schema WHERE (type='table' AND name IN (?,?)) OR (type='trigger' AND name IN (?,?,?))`,
			w.swap, w.retired, w.triggers[0], w.triggers[1], w.triggers[2]).Scan(&left); err != nil {
			return err
		}
		if left != 0 {
			submitOnlineTurn(db, swapLeftovers+" "+table, w.removeLeftovers)
		}
	}
	return nil
}

// removeLeftovers drops the copy's triggers in one turn, then empties and
// drops the copy and the retired table a batch per turn.
func (w tableSwap) removeLeftovers(ctx context.Context, db *sql.DB) (bool, error) {
	var triggers int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM main.sqlite_schema WHERE type='trigger' AND name IN (?,?,?)`,
		w.triggers[0], w.triggers[1], w.triggers[2]).Scan(&triggers); err != nil {
		return false, err
	}
	if triggers != 0 {
		_, err := runOnlineStep(ctx, db, func(ctx context.Context, tx *sql.Tx) (bool, error) {
			for _, trigger := range w.triggers {
				if _, err := tx.ExecContext(ctx, `DROP TRIGGER IF EXISTS `+quoteIdent(trigger)); err != nil {
					return false, err
				}
			}
			return true, nil
		})
		return false, err
	}
	for _, table := range []string{w.swap, w.retired} {
		exists, err := sqliteTableExists(ctx, db, table)
		if err != nil {
			return false, err
		}
		if exists {
			return false, retireBatch(ctx, db, table)
		}
	}
	return true, nil
}

func registeredMigration(v migrationVersion) (migration, bool) {
	for _, m := range registered() {
		if m.component == v.component && m.version == v.version {
			return m, true
		}
	}
	return migration{}, false
}

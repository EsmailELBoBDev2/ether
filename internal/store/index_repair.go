package store

import (
	"context"
	"database/sql"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

// Missing indexes.
//
// Ether's schema is its migrations plus the few indexes components build
// after start. Nothing used to notice when one of them went missing: an
// owner who dropped the indexes pg_stat_user_indexes showed as unused (a
// trigger's lookup, a rare write or upgrade work reads them, so idx_scan
// can be 0 for months) left the catalogue's title upsert scanning
// catalog_search_postings in a trigger, about half a second a title on a
// large library, and the catalogue refresh failed from then on.
//
// The expected indexes come from the code: index_manifest_postgres.json and
// index_manifest_sqlite.json hold every index a freshly migrated database
// has (TestIndexManifests in internal/app regenerates and checks them), and
// RegisterRuntimeIndex adds what a component builds after start.
// RegisterIndexRule says when some of them are absent on purpose (an index
// swap that replaces one, the idle copy of a table rebuilt beside itself).
//
// RepairMissingIndexes compares that set with the schema, one read of the
// catalog whose cost is the number of indexes and never the size of the
// library, once the schema has every migration and no newer release
// migrated it (schemaCurrent), and compares each index again right before
// it builds it. Nothing runs it on a timer:
// the server calls it when an online upgrade finishes, in the database
// maintenance task and in the owner's database check. Each missing or
// invalid index is rebuilt as online index work: on PostgreSQL with
// CREATE INDEX CONCURRENTLY in the index-build session
// (TryPostgresIndexBuild), on SQLite as a unit of the online work queue that
// takes one writer turn of its own (buildIndexTurn). IndexRepair tells the
// console what is being rebuilt.

// ExpectedIndex is one index Ether's schema has.
type ExpectedIndex struct {
	Name   string `json:"name"`
	Table  string `json:"table"`
	Unique bool   `json:"unique,omitempty"`
	// Def is the definition after the name, from ON. On PostgreSQL the table
	// is unqualified and the pg_trgm operator class is postgresTrigramMark.
	Def string `json:"def"`
}

// postgresTrigramMark stands for the pg_trgm GIN operator class, whichever
// schema the extension lives in.
const postgresTrigramMark = "@TRGM@"

//go:embed index_manifest_postgres.json index_manifest_sqlite.json
var indexManifestFiles embed.FS

// IndexManifestFile is the file, in this package's directory, that holds the
// expected indexes of a freshly migrated database of dialect d.
func IndexManifestFile(d Dialect) string {
	if d == Postgres {
		return "index_manifest_postgres.json"
	}
	return "index_manifest_sqlite.json"
}

var indexManifests = sync.OnceValues(func() (map[Dialect][]ExpectedIndex, error) {
	out := map[Dialect][]ExpectedIndex{}
	for _, d := range []Dialect{Postgres, SQLite} {
		raw, err := indexManifestFiles.ReadFile(IndexManifestFile(d))
		if err != nil {
			return nil, err
		}
		var indexes []ExpectedIndex
		if err := json.Unmarshal(raw, &indexes); err != nil {
			return nil, fmt.Errorf("store: %s: %w", IndexManifestFile(d), err)
		}
		out[d] = indexes
	}
	return out, nil
})

// MarshalIndexManifest is the manifest file for indexes: one index a line,
// so a migration's change reads as a short diff.
func MarshalIndexManifest(indexes []ExpectedIndex) ([]byte, error) {
	var out strings.Builder
	out.WriteString("[\n")
	for i, index := range indexes {
		line, err := json.Marshal(index)
		if err != nil {
			return nil, err
		}
		out.Write(line)
		if i < len(indexes)-1 {
			out.WriteByte(',')
		}
		out.WriteByte('\n')
	}
	out.WriteString("]\n")
	return []byte(out.String()), nil
}

// IndexRule says whether some expected indexes should exist now. Names and
// Tables select them (either matches). Expected reads a bounded number of
// rows; false leaves those indexes alone, present or not.
type IndexRule struct {
	Names    []string
	Tables   []string
	Expected func(ctx context.Context, q Querier) (bool, error)
}

var (
	indexRulesMu   sync.Mutex
	indexRules     = map[Dialect][]IndexRule{}
	runtimeIndexes = map[Dialect][]ExpectedIndex{}
)

// RegisterIndexRule adds a rule for dialect d. Call it from init.
//
// Code that drops or replaces an expected index after start needs a rule
// that says when, or the next repair builds the index again
// (TestIndexesAfterStartWork in internal/app runs that work and fails
// otherwise). A release that adds such code also adds a migration version
// to the component that owns the index, even an empty one: an older node
// of a cluster, which does not know the rule, then sees the schema ahead of
// it and repairs nothing (schemaCurrent).
func RegisterIndexRule(d Dialect, rule IndexRule) {
	indexRulesMu.Lock()
	defer indexRulesMu.Unlock()
	indexRules[d] = append(indexRules[d], rule)
}

// RegisterRuntimeIndex adds an index of dialect d that a component builds
// after start, so it is not in the manifest. expected, when set, says when
// it should exist. Call it from init.
func RegisterRuntimeIndex(d Dialect, index ExpectedIndex, expected func(ctx context.Context, q Querier) (bool, error)) {
	indexRulesMu.Lock()
	runtimeIndexes[d] = append(runtimeIndexes[d], index)
	indexRulesMu.Unlock()
	if expected != nil {
		RegisterIndexRule(d, IndexRule{Names: []string{index.Name}, Expected: expected})
	}
}

// IndexFromDDL is the index one CREATE [UNIQUE] INDEX statement builds, for
// RegisterRuntimeIndex: a component registers the statement it runs, so the
// index has a single definition.
func IndexFromDDL(ddl string) (ExpectedIndex, error) {
	match := indexStatement.FindStringSubmatch(strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(ddl), ";")))
	if match == nil {
		return ExpectedIndex{}, fmt.Errorf("store: %.80q is not a single CREATE INDEX", ddl)
	}
	return ExpectedIndex{Name: strings.Trim(match[2], `"`), Table: strings.Trim(match[4], `"`), Unique: match[1] != "", Def: strings.TrimSpace(match[3])}, nil
}

// ExpectedIndexes is every index a current schema of dialect d can have:
// the manifest and the indexes components build after start.
func ExpectedIndexes(d Dialect) ([]ExpectedIndex, error) {
	plan, err := planIndexes(d)
	return plan.expected, err
}

// liveIndex is an index the schema holds.
type liveIndex struct {
	ExpectedIndex
	valid bool
}

var (
	postgresIndexPrefix = regexp.MustCompile(`(?s)^CREATE (UNIQUE )?INDEX \S+ (ON .*)$`)
	postgresTrigram     = regexp.MustCompile(`(?:(?:"[^"]+"|[A-Za-z_][A-Za-z_0-9$]*)\.)?gin_trgm_ops\b`)
	sqliteIndexDDL      = regexp.MustCompile(`(?is)^CREATE\s+(UNIQUE\s+)?INDEX\s+(?:IF\s+NOT\s+EXISTS\s+)?(?:"[^"]+"|\S+)\s+(ON\s.+)$`)
	indexStatement      = regexp.MustCompile(`(?is)^CREATE\s+(UNIQUE\s+)?INDEX\s+(?:CONCURRENTLY\s+)?(?:IF\s+NOT\s+EXISTS\s+)?("[^"]+"|[A-Za-z_][A-Za-z_0-9$]*)\s+(ON\s+(?:ONLY\s+)?("[^"]+"|[A-Za-z_][A-Za-z_0-9$]*).*)$`)
)

// schemaIndexes reads every index of the schema q works in, but those that
// back a constraint (PostgreSQL) or that SQLite makes itself, and every
// table; with table set, only that table and its indexes. It reads the
// system catalog only.
func schemaIndexes(ctx context.Context, q Querier, d Dialect, table string) (map[string]liveIndex, map[string]bool, error) {
	indexes := map[string]liveIndex{}
	tables := map[string]bool{}
	if d == Postgres {
		var schema string
		if err := q.QueryRowContext(ctx, `SELECT quote_ident(current_schema())`).Scan(&schema); err != nil {
			return nil, nil, err
		}
		rows, err := q.QueryContext(ctx, `SELECT c.relname, t.relname, i.indisvalid, pg_get_indexdef(i.indexrelid)
			FROM pg_index i JOIN pg_class c ON c.oid=i.indexrelid JOIN pg_class t ON t.oid=i.indrelid
			WHERE t.relnamespace=to_regnamespace(current_schema()) AND (?='' OR t.relname=?)
			AND NOT EXISTS (SELECT 1 FROM pg_constraint k WHERE k.conindid=i.indexrelid)`, table, table)
		if err != nil {
			return nil, nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var ix liveIndex
			var def string
			if err := rows.Scan(&ix.Name, &ix.Table, &ix.valid, &def); err != nil {
				return nil, nil, err
			}
			match := postgresIndexPrefix.FindStringSubmatch(def)
			if match == nil {
				continue
			}
			ix.Unique = match[1] != ""
			ix.Def = postgresTrigram.ReplaceAllString(strings.Replace(match[2], "ON "+schema+".", "ON ", 1), postgresTrigramMark)
			ix.Def = strings.Replace(ix.Def, "ON ONLY "+schema+".", "ON ONLY ", 1)
			indexes[ix.Name] = ix
		}
		if err := rows.Err(); err != nil {
			return nil, nil, err
		}
		rows.Close()
		trows, err := q.QueryContext(ctx, `SELECT relname FROM pg_class WHERE relnamespace=to_regnamespace(current_schema()) AND relkind IN ('r','p') AND (?='' OR relname=?)`, table, table)
		if err != nil {
			return nil, nil, err
		}
		defer trows.Close()
		for trows.Next() {
			var name string
			if err := trows.Scan(&name); err != nil {
				return nil, nil, err
			}
			tables[name] = true
		}
		return indexes, tables, trows.Err()
	}
	rows, err := q.QueryContext(ctx, `SELECT type, name, tbl_name, COALESCE(sql,'') FROM main.sqlite_schema WHERE type IN ('index','table') AND (?='' OR tbl_name=?)`, table, table)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var kind, ddl string
		var ix liveIndex
		if err := rows.Scan(&kind, &ix.Name, &ix.Table, &ddl); err != nil {
			return nil, nil, err
		}
		if kind == "table" {
			tables[ix.Name] = true
			continue
		}
		match := sqliteIndexDDL.FindStringSubmatch(strings.TrimSpace(ddl))
		if match == nil {
			continue // an index SQLite made for a constraint
		}
		ix.Unique, ix.Def, ix.valid = match[1] != "", strings.TrimSpace(match[2]), true
		indexes[ix.Name] = ix
	}
	return indexes, tables, rows.Err()
}

// SchemaIndexManifest is the manifest of the indexes db holds: what
// TestIndexManifests writes for a freshly migrated database.
func SchemaIndexManifest(ctx context.Context, db *sql.DB) ([]ExpectedIndex, error) {
	indexes, _, err := schemaIndexes(ctx, db, DialectOf(db), "")
	if err != nil {
		return nil, err
	}
	out := make([]ExpectedIndex, 0, len(indexes))
	for _, ix := range indexes {
		out = append(out, ix.ExpectedIndex)
	}
	slices.SortFunc(out, func(a, b ExpectedIndex) int {
		return strings.Compare(a.Table+"\x00"+a.Name, b.Table+"\x00"+b.Name)
	})
	return out, nil
}

// postgresIndexStructure is what an index of pg_index i is, compared field
// by field rather than as pg_get_indexdef's text, which differs between
// PostgreSQL versions: unique or not, access method, key column count, and
// for each column what it indexes (its name, or the expression), operator
// class, order and collation, then the predicate. Each part is read from the
// server that holds both indexes, so both are spelled alike.
const postgresIndexStructure = `concat_ws('|', i.indisunique, (SELECT amname FROM pg_am WHERE oid=(SELECT relam FROM pg_class WHERE oid=i.indexrelid)), i.indnkeyatts,
	(SELECT string_agg(concat_ws(' ', pg_get_indexdef(i.indexrelid, k, true), oc.opcname, i.indoption[k-1], i.indcollation[k-1]), ',' ORDER BY k)
		FROM generate_series(1, i.indnatts) k LEFT JOIN pg_opclass oc ON oc.oid=i.indclass[k-1]),
	pg_get_expr(i.indpred, i.indrelid, true))`

// txBeginner opens a transaction: a *sql.DB, or the *sql.Conn of an
// index-build session.
type txBeginner interface {
	BeginTx(ctx context.Context, opts *sql.TxOptions) (*sql.Tx, error)
}

// postgresIndexCopyExists reports whether ix's table holds a valid index
// built exactly as ix is under another name. ix is built, in a transaction
// that is rolled back, on an empty temporary copy of its table's columns,
// and its pg_index structure is compared with each index of the table.
func postgresIndexCopyExists(ctx context.Context, begin txBeginner, ix ExpectedIndex) (bool, error) {
	def, ok := strings.CutPrefix(ix.Def, "ON "+ix.Table)
	if !ok || def == "" || (def[0] != ' ' && def[0] != '(') {
		return false, nil
	}
	tx, err := begin.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	if strings.Contains(def, postgresTrigramMark) {
		var class string
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE((`+postgresTrigramClassSQL+`), '')`).Scan(&class); err != nil || class == "" {
			return false, err
		}
		def = strings.ReplaceAll(def, postgresTrigramMark, class)
	}
	if _, err := tx.ExecContext(ctx, `CREATE TEMPORARY TABLE ether_index_shape (LIKE `+quoteIdent(ix.Table)+`) ON COMMIT DROP`); err != nil {
		return false, fmt.Errorf("compare index %s: %w", ix.Name, err)
	}
	create := `CREATE INDEX`
	if ix.Unique {
		create = `CREATE UNIQUE INDEX`
	}
	if _, err := tx.ExecContext(ctx, create+` ether_index_shape_ix ON pg_temp.ether_index_shape`+def); err != nil {
		return false, fmt.Errorf("compare index %s: %w", ix.Name, err)
	}
	var same bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pg_index i JOIN pg_class c ON c.oid=i.indexrelid
		WHERE i.indrelid=to_regclass(quote_ident(current_schema())||'.'||quote_ident(?)) AND i.indisvalid AND c.relname<>?
		AND `+postgresIndexStructure+`=(SELECT `+postgresIndexStructure+` FROM pg_index i WHERE i.indexrelid='pg_temp.ether_index_shape_ix'::regclass))`,
		ix.Table, ix.Name).Scan(&same)
	if err != nil {
		return false, fmt.Errorf("compare index %s: %w", ix.Name, err)
	}
	return same, nil
}

// indexPlan is what a check compares the schema with: dialect d's manifest
// and the indexes and rules components registered.
type indexPlan struct {
	d        Dialect
	expected []ExpectedIndex
	rules    []IndexRule
}

func planIndexes(d Dialect) (indexPlan, error) {
	manifests, err := indexManifests()
	if err != nil {
		return indexPlan{}, err
	}
	indexRulesMu.Lock()
	defer indexRulesMu.Unlock()
	return indexPlan{d: d, expected: append(slices.Clone(manifests[d]), runtimeIndexes[d]...), rules: slices.Clone(indexRules[d])}, nil
}

// wanted asks every rule that selects ix, each at most once per check
// (answers holds what they said).
func (p indexPlan) wanted(ctx context.Context, q Querier, ix ExpectedIndex, answers []*bool) (bool, error) {
	for i, rule := range p.rules {
		if !slices.Contains(rule.Names, ix.Name) && !slices.Contains(rule.Tables, ix.Table) {
			continue
		}
		if answers[i] == nil {
			ok, err := rule.Expected(ctx, q)
			if err != nil {
				return false, err
			}
			answers[i] = &ok
		}
		if !*answers[i] {
			return false, nil
		}
	}
	return true, nil
}

// missing lists the expected indexes the schema lacks, or holds invalid (a
// failed PostgreSQL concurrent build), in table order; with only set, only
// that index, read again right before it is built. current is false while
// the schema is still being migrated or upgraded, or a newer release
// migrated it: then nothing is missing. db answers what this process keeps
// in memory, q reads the schema and the rows the rules read, begin
// (PostgreSQL) opens the transaction that compares two indexes.
func (p indexPlan) missing(ctx context.Context, db *sql.DB, q Querier, begin txBeginner, only *ExpectedIndex) (missing []ExpectedIndex, current bool, err error) {
	if current, err := schemaCurrent(ctx, db, q); err != nil || !current {
		return nil, false, err
	}
	table := ""
	if only != nil {
		table = only.Table
	}
	live, tables, err := schemaIndexes(ctx, q, p.d, table)
	if err != nil {
		return nil, true, err
	}
	trigram := false
	if p.d == Postgres {
		var class string
		if err := q.QueryRowContext(ctx, `SELECT COALESCE((`+postgresTrigramClassSQL+`), '')`).Scan(&class); err != nil {
			return nil, true, err
		}
		trigram = class != ""
	}
	answers := make([]*bool, len(p.rules))
	for _, ix := range p.expected {
		if only != nil && ix.Name != only.Name {
			continue
		}
		if !tables[ix.Table] || (!trigram && strings.Contains(ix.Def, postgresTrigramMark)) {
			continue
		}
		have, present := live[ix.Name]
		if present && have.valid {
			continue
		}
		ok, err := p.wanted(ctx, q, ix, answers)
		if err != nil {
			return nil, true, err
		}
		if !ok {
			continue
		}
		if !present {
			// The same index under another name: never build a duplicate.
			copied, err := p.copyExists(ctx, begin, ix, live)
			if err != nil {
				return nil, true, err
			}
			if copied {
				continue
			}
		}
		missing = append(missing, ix)
	}
	slices.SortStableFunc(missing, func(a, b ExpectedIndex) int { return strings.Compare(a.Table, b.Table) })
	return missing, true, nil
}

// copyExists reports whether the schema holds ix, valid, under another name.
// SQLite keeps each index's statement, so the statements are compared;
// PostgreSQL compares the indexes' structure (postgresIndexCopyExists), and
// only when the table has a valid index of the same uniqueness at all.
func (p indexPlan) copyExists(ctx context.Context, begin txBeginner, ix ExpectedIndex, live map[string]liveIndex) (bool, error) {
	candidate := false
	for _, other := range live {
		if other.Table != ix.Table || !other.valid || other.Unique != ix.Unique || other.Name == ix.Name {
			continue
		}
		if p.d != Postgres {
			if indexShape(other.Def) == indexShape(ix.Def) {
				return true, nil
			}
			continue
		}
		candidate = true
	}
	if !candidate || begin == nil {
		return false, nil
	}
	return postgresIndexCopyExists(ctx, begin, ix)
}

// schemaCurrent reports whether db has every migration this binary
// registers and no upgrade work is left, and no newer release migrated it:
// only then is the manifest the schema db should have. q reads the ledger.
//
// The ledger is what tells an older node of a cluster that a newer release
// changed the schema. A release that drops an index does it in a new
// version of the component that created it (RegisterPostgresIndexDrop), so
// an older node sees that component ahead and leaves the index alone
// (TestIndexDropsStayInTheirComponent in internal/app).
func schemaCurrent(ctx context.Context, db *sql.DB, q Querier) (bool, error) {
	if UpgradeProgress(ctx, db).Pending() || OnlineIndexPending(ctx, db) {
		return false, nil
	}
	recorded, err := recordedMigrations(ctx, q)
	if err != nil {
		return false, err
	}
	sqlite := DialectOf(db) != Postgres
	top := map[string]int{}
	for _, m := range pendingFor(ctx) {
		top[m.component] = max(top[m.component], m.version)
		if recorded[migrationVersion{m.component, m.version}] {
			continue
		}
		if sqlite && len(m.sqliteIndexes) != 0 {
			// A server builds this index-only migration's indexes after it
			// listens, under names of their own, and never records it
			// (RegisterSQLiteDeferredIndexes). Its complete set is the
			// migration applied, as migrateSQLitePlan counts it; while the
			// set is incomplete, its build is still to come.
			ready, err := sqliteIndexesReady(ctx, q, m.sqliteIndexes)
			if err != nil {
				return false, err
			}
			if ready {
				continue
			}
		}
		return false, nil // behind this binary
	}
	for m := range recorded {
		if v, ok := top[m.component]; ok && m.version > v {
			// Ahead of it: a newer node of a cluster migrated db.
			return false, nil
		}
	}
	return true, nil
}

// IndexSchemaCurrent reports whether db's schema is the one this binary's
// index manifest describes, so that MissingIndexes compares anything at
// all. Tests use it to tell "nothing missing" from "nothing compared".
func IndexSchemaCurrent(ctx context.Context, db *sql.DB) (bool, error) {
	return schemaCurrent(ctx, db, db)
}

// MissingIndexes lists the expected indexes db lacks, or holds invalid (a
// failed PostgreSQL concurrent build), in table order. It is empty while
// db's schema is still being migrated or upgraded. It reads the system
// catalog and the rows the rules read, never a table's rows.
func MissingIndexes(ctx context.Context, db *sql.DB) ([]ExpectedIndex, error) {
	plan, err := planIndexes(DialectOf(db))
	if err != nil {
		return nil, err
	}
	missing, _, err := plan.missing(ctx, db, db, db, nil)
	return missing, err
}

// IndexRepairStatus is what RepairMissingIndexes is doing, for the console.
type IndexRepairStatus struct {
	// Missing names the expected indexes the last check found missing and
	// not yet rebuilt.
	Missing []string
	// Rebuilding is the index being built now, "" between builds.
	Rebuilding string
	// Queued is set when the pass found another index build running
	// (PostgreSQL builds one index at a time in the whole database, and the
	// build may be another node's) and stopped. Whoever held the session
	// starts the next pass when it releases it (OnIndexBuildReleased); a
	// builder that stops without one, such as a node that crashed, leaves
	// the next database check to do it. IndexRepair drops the indexes any
	// node has built since.
	Queued bool
	// Failed is "name: cause" of the last build that failed, and clears
	// when a build of that index succeeds. PostgreSQL tries it again at
	// the next pass; SQLite's online work queue tries it again by itself.
	Failed string
}

type indexRepairState struct {
	mu     sync.Mutex
	status IndexRepairStatus
	// running is set while a pass of RepairMissingIndexes runs.
	running bool
}

var indexRepairs sync.Map // *sql.DB -> *indexRepairState

func indexRepairOf(db *sql.DB) *indexRepairState {
	v, _ := indexRepairs.LoadOrStore(db, &indexRepairState{})
	return v.(*indexRepairState)
}

func (s *indexRepairState) update(change func(*IndexRepairStatus)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	change(&s.status)
}

// settle records that ix needs nothing more from this pass: it was built,
// or the check right before its build found it no longer missing.
func (s *indexRepairState) settle(name string) {
	s.update(func(st *IndexRepairStatus) {
		st.Rebuilding = ""
		st.Queued = false
		if strings.HasPrefix(st.Failed, name+": ") {
			st.Failed = ""
		}
		st.Missing = slices.DeleteFunc(st.Missing, func(n string) bool { return n == name })
	})
}

// IndexRepair is what RepairMissingIndexes is doing for db. It reads memory,
// and while the repair is queued behind another index build, which indexes
// of those it found missing are still missing in the schema (one read of
// pg_index for those names): any node may have built them since.
func IndexRepair(ctx context.Context, db *sql.DB) IndexRepairStatus {
	v, ok := indexRepairs.Load(db)
	if !ok {
		return IndexRepairStatus{}
	}
	s := v.(*indexRepairState)
	s.mu.Lock()
	status := s.status
	status.Missing = slices.Clone(status.Missing)
	s.mu.Unlock()
	if status.Queued && len(status.Missing) != 0 {
		built, err := postgresValidIndexes(ctx, db, status.Missing)
		if err == nil && len(built) != 0 {
			status.Missing = slices.DeleteFunc(status.Missing, func(name string) bool { return built[name] })
			s.update(func(st *IndexRepairStatus) {
				if st.Queued {
					st.Missing = slices.DeleteFunc(st.Missing, func(name string) bool { return built[name] })
					st.Queued = len(st.Missing) != 0
				}
			})
		}
		if len(status.Missing) == 0 {
			status.Queued = false
		}
	}
	if DialectOf(db) != Postgres && status.Failed == "" {
		for _, name := range status.Missing {
			if err := onlineFailure(db, indexRepairWork(name)); err != nil && !writeInterrupted(err) {
				status.Failed = name + ": " + err.Error()
				break
			}
		}
	}
	return status
}

// postgresValidIndexes is the subset of names that are valid indexes of
// the current schema.
func postgresValidIndexes(ctx context.Context, db *sql.DB, names []string) (map[string]bool, error) {
	args := make([]any, len(names))
	for i, name := range names {
		args[i] = name
	}
	rows, err := db.QueryContext(ctx, `SELECT c.relname FROM pg_index i JOIN pg_class c ON c.oid=i.indexrelid
		WHERE c.relnamespace=to_regnamespace(current_schema()) AND i.indisvalid AND c.relname IN (`+Placeholders(len(args))+`)`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	valid := map[string]bool{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		valid[name] = true
	}
	return valid, rows.Err()
}

// Pending reports whether an expected index is missing.
func (s IndexRepairStatus) Pending() bool { return len(s.Missing) != 0 }

func indexRepairWork(name string) string { return "rebuild missing index " + name }

// RepairMissingIndexes finds the expected indexes db lacks and rebuilds
// them. PostgreSQL builds them here, one at a time; SQLite queues each as a
// unit of online work (ServeOnlineWork runs it). Each index is checked
// again right before its build, against the schema and the rules as they
// are then. It returns how many were missing. A call while a pass runs
// returns at once: that pass rebuilds them.
func RepairMissingIndexes(ctx context.Context, db *sql.DB, log *slog.Logger) (int, error) {
	if db == nil {
		return 0, nil
	}
	if log == nil {
		log = slog.Default()
	}
	state := indexRepairOf(db)
	state.mu.Lock()
	if state.running {
		// A pass runs: this call joins it.
		n := len(state.status.Missing)
		state.mu.Unlock()
		return n, nil
	}
	state.running = true
	state.mu.Unlock()
	defer state.update(func(s *IndexRepairStatus) {
		state.running = false
		s.Rebuilding = ""
	})
	plan, err := planIndexes(DialectOf(db))
	if err != nil {
		return 0, err
	}
	missing, _, err := plan.missing(ctx, db, db, db, nil)
	if err != nil {
		return 0, err
	}
	names := make([]string, len(missing))
	for i, ix := range missing {
		names[i] = ix.Name
	}
	state.update(func(s *IndexRepairStatus) {
		s.Missing, s.Rebuilding, s.Queued = names, "", false
		if len(names) == 0 {
			s.Failed = ""
		}
	})
	if len(missing) == 0 {
		return 0, nil
	}
	listed := names
	if len(listed) > 20 {
		listed = append(slices.Clone(listed[:20]), fmt.Sprintf("and %d more", len(names)-20))
	}
	log.Warn("database: rebuilding missing indexes", "count", len(missing), "indexes", strings.Join(listed, ", "))
	if plan.d == Postgres {
		return len(missing), repairPostgresIndexes(ctx, db, plan, state, missing, log)
	}
	for _, ix := range missing {
		submitOnlineTurn(db, indexRepairWork(ix.Name), sqliteIndexRepairTurn(plan, state, ix, log))
	}
	return len(missing), nil
}

// repairPostgresIndexes builds the missing indexes one at a time in the
// index-build session, checking each again inside the session right before
// its build. When another builder holds the session (another node, or this
// one's own index work), the pass stops at once and says it is queued: it
// never waits for the lock (TryPostgresIndexBuild says why). The holder
// starts the next pass when it releases the session.
func repairPostgresIndexes(ctx context.Context, db *sql.DB, plan indexPlan, state *indexRepairState, missing []ExpectedIndex, log *slog.Logger) error {
	var failed error
	for i, ix := range missing {
		var building, stale bool
		began := time.Now()
		// Its own release starts no pass: this one goes on.
		built, err := tryPostgresIndexBuild(ctx, db, false, func(conn *sql.Conn) error {
			// The session excludes migrations and every other index
			// builder until the build ends: what this check sees holds
			// for the build.
			now, current, err := plan.missing(ctx, db, conn, conn, &ix)
			if err != nil || len(now) == 0 {
				stale = err == nil && !current
				return err
			}
			building = true
			state.update(func(s *IndexRepairStatus) { s.Rebuilding = ix.Name })
			def := strings.TrimPrefix(ix.Def, "ON ")
			if strings.Contains(def, postgresTrigramMark) {
				class, err := PostgresTrigramClass(ctx, conn)
				if err != nil || class == "" {
					return err
				}
				def = strings.ReplaceAll(def, postgresTrigramMark, class)
			}
			return buildPostgresIndex(ctx, conn, ix.Name, def, ix.Unique)
		})
		if ctx.Err() != nil {
			state.update(func(s *IndexRepairStatus) { s.Rebuilding = "" })
			return ctx.Err()
		}
		switch {
		case stale:
			// The schema is being migrated, or a newer release migrated
			// it: this binary's manifest no longer says what it should
			// hold. Nothing is rebuilt; the next check compares again.
			log.Info("database: the schema changed during the missing-index rebuild; stopping it")
			state.update(func(s *IndexRepairStatus) { s.Missing, s.Rebuilding, s.Queued = nil, "", false })
			return failed
		case err != nil:
			// One that fails does not hold back the others.
			state.update(func(s *IndexRepairStatus) { s.Rebuilding, s.Failed = "", ix.Name+": "+err.Error() })
			log.Warn("database: could not rebuild a missing index, will retry", "index", ix.Name, "err", err)
			failed = errors.Join(failed, err)
		case built:
			state.settle(ix.Name)
			if building {
				log.Info("database: rebuilt a missing index", "index", ix.Name, "table", ix.Table, "took", time.Since(began).Round(time.Millisecond))
			}
		default:
			// Another builder holds the session, or the build met a lock
			// it could not wait for. The rest is queued behind it.
			state.update(func(s *IndexRepairStatus) { s.Rebuilding, s.Queued = "", true })
			log.Info("database: another index build is running; the missing indexes are rebuilt when it finishes", "left", len(missing)-i)
			return failed
		}
	}
	return failed
}

// sqliteIndexRepairTurn is the online work unit that rebuilds ix in one
// writer turn of its own (buildIndexTurnIf), checking right before the
// build, inside the turn, that ix is still missing and wanted.
func sqliteIndexRepairTurn(plan indexPlan, state *indexRepairState, ix ExpectedIndex, log *slog.Logger) onlineUnit {
	return func(ctx context.Context, db *sql.DB) (bool, error) {
		create := `CREATE INDEX `
		if ix.Unique {
			create = `CREATE UNIQUE INDEX `
		}
		stale := false
		wanted := func(ctx context.Context, q Querier) (bool, error) {
			now, current, err := plan.missing(ctx, db, q, nil, &ix)
			stale = err == nil && !current
			return len(now) != 0, err
		}
		began := time.Now()
		state.update(func(s *IndexRepairStatus) { s.Rebuilding = ix.Name })
		built, err := buildIndexTurnIf(ctx, db, SQLiteIndex{Name: ix.Name, DDL: create + quoteIdent(ix.Name) + ` ` + ix.Def}, wanted)
		if err != nil {
			state.update(func(s *IndexRepairStatus) { s.Rebuilding = "" })
			if errors.Is(err, context.Canceled) || writeInterrupted(err) {
				return false, err
			}
			return false, fmt.Errorf("index %s: %w", ix.Name, err)
		}
		if stale {
			// The schema is being upgraded: this unit leaves it alone, and
			// the next check compares again.
			state.update(func(s *IndexRepairStatus) { s.Missing, s.Rebuilding = nil, "" })
			return true, nil
		}
		state.settle(ix.Name)
		if built {
			log.Info("database: rebuilt a missing index", "index", ix.Name, "table", ix.Table, "took", time.Since(began).Round(time.Millisecond))
		}
		return true, nil
	}
}

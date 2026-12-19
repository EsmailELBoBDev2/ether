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
// RunIndexRepair compares that set with the schema, one read of the catalog
// whose cost is the number of indexes and never the size of the library,
// once the schema has every migration, and again every hour. Each missing
// or invalid index is rebuilt as online index work: on PostgreSQL with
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

// liveIndex is an index the schema holds.
type liveIndex struct {
	ExpectedIndex
	valid bool
}

var (
	postgresIndexPrefix = regexp.MustCompile(`(?s)^CREATE (UNIQUE )?INDEX \S+ (ON .*)$`)
	postgresTrigram     = regexp.MustCompile(`(?:(?:"[^"]+"|[A-Za-z_][A-Za-z_0-9$]*)\.)?gin_trgm_ops\b`)
	sqliteIndexDDL      = regexp.MustCompile(`(?is)^CREATE\s+(UNIQUE\s+)?INDEX\s+(?:IF\s+NOT\s+EXISTS\s+)?(?:"[^"]+"|\S+)\s+(ON\s.+)$`)
)

// schemaIndexes reads every index of the schema db works in, but those that
// back a constraint (PostgreSQL) or that SQLite makes itself, and every
// table. It reads the system catalog only.
func schemaIndexes(ctx context.Context, db Querier, d Dialect) (map[string]liveIndex, map[string]bool, error) {
	indexes := map[string]liveIndex{}
	tables := map[string]bool{}
	if d == Postgres {
		var schema string
		if err := db.QueryRowContext(ctx, `SELECT quote_ident(current_schema())`).Scan(&schema); err != nil {
			return nil, nil, err
		}
		rows, err := db.QueryContext(ctx, `SELECT c.relname, t.relname, i.indisvalid, pg_get_indexdef(i.indexrelid)
			FROM pg_index i JOIN pg_class c ON c.oid=i.indexrelid JOIN pg_class t ON t.oid=i.indrelid
			WHERE t.relnamespace=to_regnamespace(current_schema())
			AND NOT EXISTS (SELECT 1 FROM pg_constraint k WHERE k.conindid=i.indexrelid)`)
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
		trows, err := db.QueryContext(ctx, `SELECT relname FROM pg_class WHERE relnamespace=to_regnamespace(current_schema()) AND relkind IN ('r','p')`)
		if err != nil {
			return nil, nil, err
		}
		defer trows.Close()
		for trows.Next() {
			var table string
			if err := trows.Scan(&table); err != nil {
				return nil, nil, err
			}
			tables[table] = true
		}
		return indexes, tables, trows.Err()
	}
	rows, err := db.QueryContext(ctx, `SELECT type, name, tbl_name, COALESCE(sql,'') FROM main.sqlite_schema WHERE type IN ('index','table')`)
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
	indexes, _, err := schemaIndexes(ctx, db, DialectOf(db))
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

// sameShape reports whether two definitions build the same index.
func sameShape(d Dialect, a, b ExpectedIndex) bool {
	if a.Unique != b.Unique {
		return false
	}
	if d == Postgres {
		return a.Def == b.Def
	}
	return indexShape(a.Def) == indexShape(b.Def)
}

// schemaCurrent reports whether db has every migration this binary
// registers and no upgrade work is left: only then is the manifest the
// schema db should have.
func schemaCurrent(ctx context.Context, db *sql.DB) (bool, error) {
	if UpgradeProgress(ctx, db).Pending() || OnlineIndexPending(ctx, db) {
		return false, nil
	}
	recorded, err := recordedMigrations(ctx, db)
	if err != nil {
		return false, err
	}
	top := map[string]int{}
	for _, m := range pendingFor(ctx) {
		if !recorded[migrationVersion{m.component, m.version}] {
			return false, nil // behind this binary
		}
		top[m.component] = max(top[m.component], m.version)
	}
	for m := range recorded {
		if v, ok := top[m.component]; ok && m.version > v {
			// Ahead of it: a newer node of a cluster migrated db.
			return false, nil
		}
	}
	return true, nil
}

// MissingIndexes lists the expected indexes db lacks, or holds invalid (a
// failed PostgreSQL concurrent build), in table order. It is empty while
// db's schema is still being migrated or upgraded. It reads the system
// catalog and the rows the rules read, never a table's rows.
func MissingIndexes(ctx context.Context, db *sql.DB) ([]ExpectedIndex, error) {
	d := DialectOf(db)
	manifests, err := indexManifests()
	if err != nil {
		return nil, err
	}
	if current, err := schemaCurrent(ctx, db); err != nil || !current {
		return nil, err
	}
	live, tables, err := schemaIndexes(ctx, db, d)
	if err != nil {
		return nil, err
	}
	trigram := false
	if d == Postgres {
		var class string
		if err := db.QueryRowContext(ctx, `SELECT COALESCE((`+postgresTrigramClassSQL+`), '')`).Scan(&class); err != nil {
			return nil, err
		}
		trigram = class != ""
	}
	indexRulesMu.Lock()
	expected := append(slices.Clone(manifests[d]), runtimeIndexes[d]...)
	rules := slices.Clone(indexRules[d])
	indexRulesMu.Unlock()
	answers := make([]*bool, len(rules))
	wanted := func(ix ExpectedIndex) (bool, error) {
		for i, rule := range rules {
			if !slices.Contains(rule.Names, ix.Name) && !slices.Contains(rule.Tables, ix.Table) {
				continue
			}
			if answers[i] == nil {
				ok, err := rule.Expected(ctx, db)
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
	byTable := map[string][]liveIndex{}
	for _, ix := range live {
		byTable[ix.Table] = append(byTable[ix.Table], ix)
	}
	var missing []ExpectedIndex
	for _, ix := range expected {
		if !tables[ix.Table] || (!trigram && strings.Contains(ix.Def, postgresTrigramMark)) {
			continue
		}
		if have, ok := live[ix.Name]; ok && have.valid {
			continue
		} else if !ok && slices.ContainsFunc(byTable[ix.Table], func(other liveIndex) bool {
			return other.valid && sameShape(d, other.ExpectedIndex, ix)
		}) {
			// The same index under another name: never build a duplicate.
			continue
		}
		ok, err := wanted(ix)
		if err != nil {
			return nil, err
		}
		if ok {
			missing = append(missing, ix)
		}
	}
	slices.SortStableFunc(missing, func(a, b ExpectedIndex) int { return strings.Compare(a.Table, b.Table) })
	return missing, nil
}

// IndexRepairStatus is what RunIndexRepair is doing, for the console.
type IndexRepairStatus struct {
	// Missing names the expected indexes the last check found missing and
	// not yet rebuilt.
	Missing []string
	// Rebuilding is the index being built now, "" between builds.
	Rebuilding string
	// Failed is "name: cause" of the last build that failed. It is tried
	// again, and the entry clears when a build succeeds.
	Failed string
}

type indexRepairState struct {
	mu     sync.Mutex
	status IndexRepairStatus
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

// IndexRepair is what RunIndexRepair is doing for db. It reads memory only.
func IndexRepair(db *sql.DB) IndexRepairStatus {
	v, ok := indexRepairs.Load(db)
	if !ok {
		return IndexRepairStatus{}
	}
	s := v.(*indexRepairState)
	s.mu.Lock()
	status := s.status
	status.Missing = slices.Clone(status.Missing)
	s.mu.Unlock()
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

// Pending reports whether an expected index is missing.
func (s IndexRepairStatus) Pending() bool { return len(s.Missing) != 0 }

const (
	// indexRepairInterval is how often the schema is checked again once it
	// has every index.
	indexRepairInterval = time.Hour
	// indexRepairRecheck is how soon it is checked again while indexes are
	// missing, or while the schema is not current yet.
	indexRepairRecheck = time.Minute
)

func indexRepairWork(name string) string { return "rebuild missing index " + name }

// RunIndexRepair rebuilds the expected indexes db lacks until ctx ends: at
// once, then every hour. A server calls it once it is listening.
func RunIndexRepair(ctx context.Context, db *sql.DB, log *slog.Logger) {
	if db == nil {
		return
	}
	if log == nil {
		log = slog.Default()
	}
	failures := 0
	for ctx.Err() == nil {
		wait := indexRepairInterval
		missing, err := RepairMissingIndexes(ctx, db, log)
		switch {
		case ctx.Err() != nil:
			return
		case err != nil:
			failures++
			wait = onlineRetryDelay(failures)
			log.Warn("database: missing indexes not rebuilt yet, will retry", "err", err, "in", wait)
		case missing != 0:
			failures = 0
			wait = indexRepairRecheck
		default:
			failures = 0
			if current, cerr := schemaCurrent(ctx, db); cerr == nil && !current {
				wait = indexRepairRecheck
			}
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

// RepairMissingIndexes is one pass of RunIndexRepair: it finds the expected
// indexes db lacks and rebuilds them. PostgreSQL builds them here, one at a
// time; SQLite queues each as a unit of online work (ServeOnlineWork runs
// it). It returns how many were missing.
func RepairMissingIndexes(ctx context.Context, db *sql.DB, log *slog.Logger) (int, error) {
	if log == nil {
		log = slog.Default()
	}
	state := indexRepairOf(db)
	missing, err := MissingIndexes(ctx, db)
	if err != nil {
		return 0, err
	}
	names := make([]string, len(missing))
	for i, ix := range missing {
		names[i] = ix.Name
	}
	state.update(func(s *IndexRepairStatus) {
		s.Missing = names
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
	if DialectOf(db) == Postgres {
		return len(missing), repairPostgresIndexes(ctx, db, state, missing, log)
	}
	for _, ix := range missing {
		submitOnlineTurn(db, indexRepairWork(ix.Name), sqliteIndexRepairTurn(state, ix, log))
	}
	return len(missing), nil
}

// repairPostgresIndexes builds the missing indexes one at a time in the
// index-build session. Another node that holds the session is building
// them already: the next check sees what it built.
func repairPostgresIndexes(ctx context.Context, db *sql.DB, state *indexRepairState, missing []ExpectedIndex, log *slog.Logger) error {
	var failed error
	for _, ix := range missing {
		state.update(func(s *IndexRepairStatus) { s.Rebuilding = ix.Name })
		began := time.Now()
		built, err := TryPostgresIndexBuild(ctx, db, func(conn *sql.Conn) error {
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
		state.update(func(s *IndexRepairStatus) {
			s.Rebuilding = ""
			if err != nil && ctx.Err() == nil {
				s.Failed = ix.Name + ": " + err.Error()
			} else if built {
				if strings.HasPrefix(s.Failed, ix.Name+": ") {
					s.Failed = ""
				}
				s.Missing = slices.DeleteFunc(s.Missing, func(name string) bool { return name == ix.Name })
			}
		})
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			// One that fails does not hold back the others.
			log.Warn("database: could not rebuild a missing index, will retry", "index", ix.Name, "err", err)
			failed = errors.Join(failed, err)
			continue
		}
		if !built {
			return failed
		}
		log.Info("database: rebuilt a missing index", "index", ix.Name, "table", ix.Table, "took", time.Since(began).Round(time.Millisecond))
	}
	return failed
}

// sqliteIndexRepairTurn is the online work unit that rebuilds ix.
func sqliteIndexRepairTurn(state *indexRepairState, ix ExpectedIndex, log *slog.Logger) onlineUnit {
	return func(ctx context.Context, db *sql.DB) (bool, error) {
		state.update(func(s *IndexRepairStatus) { s.Rebuilding = ix.Name })
		began := time.Now()
		var err error
		if ix.Unique {
			// buildIndexTurn builds plain indexes. A unique one is rarely
			// large; it is one writer turn of its own.
			_, err = runOnlineStep(ctx, db, func(ctx context.Context, tx *sql.Tx) (bool, error) {
				_, err := tx.ExecContext(ctx, `CREATE UNIQUE INDEX IF NOT EXISTS `+quoteIdent(ix.Name)+` `+ix.Def)
				return true, err
			})
		} else {
			err = buildIndexTurn(ctx, db, SQLiteIndex{Name: ix.Name, DDL: `CREATE INDEX ` + quoteIdent(ix.Name) + ` ` + ix.Def})
		}
		state.update(func(s *IndexRepairStatus) {
			s.Rebuilding = ""
			if err == nil {
				if strings.HasPrefix(s.Failed, ix.Name+": ") {
					s.Failed = ""
				}
				s.Missing = slices.DeleteFunc(s.Missing, func(name string) bool { return name == ix.Name })
			}
		})
		if err != nil {
			if errors.Is(err, context.Canceled) || writeInterrupted(err) {
				return false, err
			}
			return false, fmt.Errorf("index %s: %w", ix.Name, err)
		}
		log.Info("database: rebuilt a missing index", "index", ix.Name, "table", ix.Table, "took", time.Since(began).Round(time.Millisecond))
		return true, nil
	}
}

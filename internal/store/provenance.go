package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

// Each schema_migrations row records who applied it: fingerprint is the
// migration as the applying binary defined it (migration.fingerprint) and
// build is that binary's Ether version. Rows from before these columns
// existed keep both empty.
//
// Only an official release checks, and only rows that another kind of
// build applied (a fork, a development or pull-request build); rows an
// official release applied are trusted as before, and so is every row when
// this binary is not a release itself. A checked row is foreign when this
// binary registers its component but does not define that version (a fork
// went beyond it), or defines it differently and the tables or columns its
// SQL creates are missing (another build used the version for something
// else). A different fingerprint alone is not enough: releases sometimes
// correct an old migration's SQL. Opening a foreign schema stops before
// anything changes (ForeignSchemaError): migrating it would skip that
// version or fail part-way.

// runningBuild is the Ether version of the running binary, set once by the
// app before it opens the database (SetBuild). Store does not import the
// updater package, whose tests reach back into store.
var runningBuild atomic.Value

// SetBuild records the running binary's version for schema_migrations rows.
// Until it is called the build is unknown: rows record no build, nothing is
// checked and no copy is taken (tools that open the database on their own).
func SetBuild(version string) { runningBuild.Store(strings.TrimSpace(version)) }

// buildVersion is the running binary's version (a test seam).
var buildVersion = func() string {
	v, _ := runningBuild.Load().(string)
	return v
}

// releaseVersion matches the versions release.yml builds from a v* tag.
var releaseVersion = regexp.MustCompile(`^v?\d+\.\d+\.\d+(-[0-9A-Za-z.-]+)?$`)

// releaseBuild reports whether version is an official release, as
// release.yml builds one from a v* tag ("0.4.0", "0.4.0-beta.1").
// Development builds ("dev"), pull-request images ("pr-123"), goreleaser
// snapshots and versions with build metadata, which fork and local builds
// carry ("0.3.35+fork.133"), are not.
func releaseBuild(version string) bool {
	v := strings.TrimSpace(version)
	if v == "" || strings.ContainsRune(v, '+') || strings.Contains(strings.ToUpper(v), "SNAPSHOT") {
		return false
	}
	return releaseVersion.MatchString(v)
}

// fingerprint identifies the migration as this binary applies it on d: the
// SQL it runs or, for a Go data migration, the SQL registered with it,
// marked as applied by code (a function has no identity that survives a
// rebuild).
func (m migration) fingerprint(d Dialect) string {
	apply := m.sqliteApply != nil
	if d == Postgres {
		apply = m.pgApply != nil
	}
	h := sha256.New()
	h.Write([]byte(m.sqlFor(d)))
	if apply {
		h.Write([]byte("\x00go"))
	}
	return hex.EncodeToString(h.Sum(nil))
}

// migrationColumns are added to a schema_migrations table created before
// they existed. Older binaries insert rows without them.
var migrationColumns = []string{"fingerprint", "build"}

func migrationColumnsQuery(d Dialect) string {
	if d == Postgres {
		return `SELECT column_name FROM information_schema.columns WHERE table_schema=current_schema() AND table_name='schema_migrations'`
	}
	return `SELECT name FROM pragma_table_info('schema_migrations')`
}

// migrationColumnSet lists schema_migrations' columns (none when the table
// does not exist).
func migrationColumnSet(ctx context.Context, q Querier, d Dialect) (map[string]bool, error) {
	rows, err := q.QueryContext(ctx, migrationColumnsQuery(d))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	have := map[string]bool{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		have[strings.ToLower(name)] = true
	}
	return have, rows.Err()
}

// ensureMigrationColumns adds the provenance columns to an existing
// schema_migrations table. Existing rows keep them empty: who applied them
// is not known.
func ensureMigrationColumns(ctx context.Context, q queryer, d Dialect) error {
	have, err := migrationColumnSet(ctx, q, d)
	if err != nil {
		return err
	}
	for _, c := range migrationColumns {
		if have[c] {
			continue
		}
		if _, err := q.ExecContext(ctx, `ALTER TABLE schema_migrations ADD COLUMN `+c+` TEXT NOT NULL DEFAULT ''`); err != nil {
			return fmt.Errorf("store: record migration builds: %w", err)
		}
	}
	return nil
}

// appliedBy is a schema_migrations row and the build that applied it.
type appliedBy struct {
	component string
	version   int
	build     string
}

func (a appliedBy) String() string {
	return fmt.Sprintf("%s/%d by %s", a.component, a.version, a.build)
}

// foreignApplied lists the rows that a build other than an official
// release applied and that this binary (registering ms) would misread: a
// version of a component it registers that it does not define, or defines
// differently with tables or columns the database lacks. Components it does
// not register are ignored, as by SchemaAhead.
func foreignApplied(ctx context.Context, q Querier, d Dialect, ms []migration) ([]appliedBy, error) {
	have, err := migrationColumnSet(ctx, q, d)
	if err != nil || !have["build"] || !have["fingerprint"] {
		return nil, err
	}
	defined := make(map[string]migration, len(ms))
	components := map[string]bool{}
	for _, m := range ms {
		defined[m.component+"/"+strconv.Itoa(m.version)] = m
		components[m.component] = true
	}
	rows, err := q.QueryContext(ctx, `SELECT component, version, fingerprint, build FROM schema_migrations WHERE build <> '' ORDER BY component, version`)
	if err != nil {
		return nil, err
	}
	type candidate struct {
		applied appliedBy
		m       migration
		defined bool
	}
	var candidates []candidate
	for rows.Next() {
		var a appliedBy
		var fp string
		if err := rows.Scan(&a.component, &a.version, &fp, &a.build); err != nil {
			rows.Close()
			return nil, err
		}
		if releaseBuild(a.build) || !components[a.component] {
			continue
		}
		m, ok := defined[a.component+"/"+strconv.Itoa(a.version)]
		if ok && (fp == "" || fp == m.fingerprint(d)) {
			continue
		}
		candidates = append(candidates, candidate{a, m, ok})
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// The schema is read only once something needs it, after the rows are
	// closed (a transaction runs one query at a time).
	var schema map[string]map[string]bool
	var history schemaHistory
	var out []appliedBy
	for _, c := range candidates {
		if c.defined {
			if schema == nil {
				if schema, err = schemaColumns(ctx, q, d); err != nil {
					return nil, err
				}
				history = migrationHistory()
			}
			if !c.m.missingFrom(d, schema, history) {
				continue
			}
		}
		out = append(out, c.applied)
	}
	return out, nil
}

var (
	reCreateTable = regexp.MustCompile(`(?i)\bCREATE\s+TABLE\s+(?:IF\s+NOT\s+EXISTS\s+)?"?([A-Za-z_][A-Za-z0-9_]*)`)
	reAddColumn   = regexp.MustCompile(`(?i)\bALTER\s+TABLE\s+(?:IF\s+EXISTS\s+)?"?([A-Za-z_][A-Za-z0-9_]*)"?\s+ADD\s+COLUMN\s+(?:IF\s+NOT\s+EXISTS\s+)?"?([A-Za-z_][A-Za-z0-9_]*)`)
	reRenameTable = regexp.MustCompile(`(?i)\bALTER\s+TABLE\s+(?:IF\s+EXISTS\s+)?"?([A-Za-z_][A-Za-z0-9_]*)"?\s+RENAME\s+TO\b`)
)

// missingFrom reports whether a table or column this migration's SQL
// creates on d is absent from schema (table -> columns, lower case).
// Indexes are not checked: later migrations rename and drop them freely.
// Objects any registered migration drops or renames (history, and table
// renames read here) are not expected either. A migration written in Go,
// or SQL that creates no table or column, expects nothing.
func (m migration) missingFrom(d Dialect, schema map[string]map[string]bool, history schemaHistory) bool {
	if (d == Postgres && m.pgApply != nil) || (d != Postgres && m.sqliteApply != nil) {
		return false
	}
	renamedAway := map[string]bool{}
	for _, mm := range registered() {
		texts := []string{mm.sql}
		for _, o := range mm.overrides {
			texts = append(texts, o)
		}
		for _, text := range texts {
			for _, g := range reRenameTable.FindAllStringSubmatch(text, -1) {
				renamedAway[strings.ToLower(g[1])] = true
			}
		}
	}
	gone := func(table string) bool { return history.tables[table] || renamedAway[table] }
	// Comments and string literals are not statements; quoted identifiers
	// are names.
	var b strings.Builder
	for _, seg := range splitSQL(m.sqlFor(d)) {
		if seg.code || strings.HasPrefix(seg.text, `"`) {
			b.WriteString(seg.text)
		} else {
			b.WriteByte(' ')
		}
	}
	text := b.String()
	for _, g := range reCreateTable.FindAllStringSubmatch(text, -1) {
		if t := strings.ToLower(g[1]); !gone(t) && schema[t] == nil {
			return true
		}
	}
	for _, g := range reAddColumn.FindAllStringSubmatch(text, -1) {
		t, c := strings.ToLower(g[1]), strings.ToLower(g[2])
		if gone(t) || history.columns[t][c] || history.renamed[t][c] != "" {
			continue
		}
		if !schema[t][c] {
			return true
		}
	}
	return false
}

// schemaColumns reads every table of the database and its columns, lower
// case.
func schemaColumns(ctx context.Context, q Querier, d Dialect) (map[string]map[string]bool, error) {
	query := `SELECT m.name, p.name FROM sqlite_master m, pragma_table_info(m.name) p WHERE m.type='table'`
	if d == Postgres {
		query = `SELECT table_name, column_name FROM information_schema.columns WHERE table_schema=current_schema()`
	}
	rows, err := q.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]map[string]bool{}
	for rows.Next() {
		var t, c string
		if err := rows.Scan(&t, &c); err != nil {
			return nil, err
		}
		t = strings.ToLower(t)
		if out[t] == nil {
			out[t] = map[string]bool{}
		}
		out[t][strings.ToLower(c)] = true
	}
	return out, rows.Err()
}

// ForeignSchemaError means a build of Ether that is not an official release
// applied migrations this binary defines differently or not at all. The
// database was left as it was.
type ForeignSchemaError struct {
	// Applied lists the rows ("problems/1 by 0.3.35+fork.133").
	Applied []string
	// Snapshot is the newest copy kept from before such a build, if any.
	Snapshot string
}

func (e *ForeignSchemaError) Error() string {
	shown, more := e.Applied, ""
	if len(shown) > 3 {
		shown, more = shown[:3], fmt.Sprintf(" and %d more", len(e.Applied)-3)
	}
	msg := "store: this database was changed by a different build of Ether (" + strings.Join(shown, ", ") + more + "); "
	if e.Snapshot != "" {
		return msg + "restore the copy from before that build: " + e.Snapshot
	}
	return msg + "restore a backup from before that build"
}

// IsForeignSchema reports whether err is a ForeignSchemaError.
func IsForeignSchema(err error) bool {
	var e *ForeignSchemaError
	return errors.As(err, &e)
}

// checkForeignSchema stops an official release opening a database another
// build changed (see ForeignSchemaError); other builds never stop. path names a SQLite database, whose copy from
// before such a build the error points to; it is "" otherwise.
func checkForeignSchema(ctx context.Context, q Querier, d Dialect, path string) error {
	if !releaseBuild(buildVersion()) {
		return nil
	}
	found, err := foreignApplied(ctx, q, d, registered())
	if err != nil || len(found) == 0 {
		return err
	}
	e := &ForeignSchemaError{}
	for _, a := range found {
		e.Applied = append(e.Applied, a.String())
	}
	if path != "" {
		e.Snapshot = newestBeforeBuild(path)
	}
	return e
}

// The copy kept when a build that is not an official release first
// migrates a database only releases have migrated is named after the
// database and that build: ether.db.before-0.3.35+fork.133.bak. Unlike the
// pre-migrate snapshot it is never retired; it is how the owner goes back
// to an official release when that build's schema conflicts with it.
const (
	beforeBuildInfix  = ".before-"
	beforeBuildSuffix = ".bak"
)

// beforeBuildPath names the copy of the database at path from before build.
func beforeBuildPath(path, build string) string {
	safe := strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '-', r == '+', r == '_':
			return r
		}
		return '_'
	}, strings.TrimSpace(build))
	if len(safe) > 64 {
		safe = safe[:64]
	}
	if safe == "" {
		safe = "unknown"
	}
	return path + beforeBuildInfix + safe + beforeBuildSuffix
}

// newestBeforeBuild returns the most recent copy kept from before a
// non-release build, or "". Every such copy holds a database only releases
// had migrated.
func newestBeforeBuild(path string) string {
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		return ""
	}
	prefix := filepath.Base(path) + beforeBuildInfix
	var best string
	var newest time.Time
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasPrefix(name, prefix) || !strings.HasSuffix(name, beforeBuildSuffix) {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		if best == "" || info.ModTime().After(newest) {
			best, newest = filepath.Join(filepath.Dir(path), name), info.ModTime()
		}
	}
	return best
}

// snapshotBeforeBuild keeps a consistent copy (VACUUM INTO) of the SQLite
// database at path before build, when build is not an official release,
// has migrations to apply, and no row so far was applied by a build that
// is not an official release. files are stored beside it, as with the
// pre-migrate snapshot. An existing copy for build is kept. It returns the
// copy's path when it wrote one.
func snapshotBeforeBuild(ctx context.Context, db *sql.DB, path, build string, ms []migration, files []SnapshotFile, progress func(Progress)) (string, error) {
	if build == "" || releaseBuild(build) {
		return "", nil
	}
	pending, err := pendingMigrations(ctx, db, ms)
	if err != nil || pending == 0 {
		return "", err
	}
	have, err := migrationColumnSet(ctx, db, SQLite)
	if err != nil {
		return "", err
	}
	if have["build"] {
		rows, err := db.QueryContext(ctx, `SELECT DISTINCT build FROM schema_migrations WHERE build <> ''`)
		if err != nil {
			return "", err
		}
		other := false
		for rows.Next() {
			var b string
			if err := rows.Scan(&b); err != nil {
				rows.Close()
				return "", err
			}
			other = other || !releaseBuild(b)
		}
		rows.Close()
		if err := rows.Err(); err != nil || other {
			return "", err
		}
	}
	dst := beforeBuildPath(path, build)
	if _, err := os.Stat(dst); err == nil {
		return "", nil
	}
	for _, f := range files {
		if f.Name == "" || filepath.Base(f.Name) != f.Name || f.Name == "." || f.Name == ".." {
			return "", fmt.Errorf("snapshot file name %q", f.Name)
		}
	}
	tmp := dst + ".tmp"
	tmpFiles := dst + PreMigrateFilesSuffix + ".tmp"
	cleanup := func() { os.Remove(tmp); os.RemoveAll(tmpFiles) }
	if err := os.Remove(tmp); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	if err := os.RemoveAll(tmpFiles); err != nil {
		return "", err
	}
	// VACUUM INTO needs an absent or empty target; creating it empty first
	// fixes its mode (the copy holds the same credentials as the database).
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return "", err
	}
	f.Close()
	report(progress, Progress{Stage: StageSnapshot, Total: pending})
	if _, err := db.ExecContext(ctx, `VACUUM INTO ?`, tmp); err != nil {
		cleanup()
		return "", fmt.Errorf("vacuum into %s: %w", tmp, err)
	}
	if len(files) > 0 {
		if err := os.Mkdir(tmpFiles, 0o700); err != nil {
			cleanup()
			return "", err
		}
		for _, sf := range files {
			if err := os.WriteFile(filepath.Join(tmpFiles, sf.Name), sf.Data, 0o600); err != nil {
				cleanup()
				return "", err
			}
		}
		if err := os.RemoveAll(dst + PreMigrateFilesSuffix); err != nil {
			cleanup()
			return "", err
		}
		if err := os.Rename(tmpFiles, dst+PreMigrateFilesSuffix); err != nil {
			cleanup()
			return "", err
		}
	}
	// The database copy goes in place last: once it exists, the copy is
	// complete and is never taken again for this build.
	if err := os.Rename(tmp, dst); err != nil {
		cleanup()
		return "", err
	}
	return dst, nil
}

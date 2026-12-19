package store

import (
	"regexp"
	"strings"
)

// MigrationScript describes one registered migration as an online SQLite
// upgrade treats it. Tests use it to hold new migrations to the rule that
// nothing reads or writes rows in proportion to a table before the server
// listens.
type MigrationScript struct {
	Component string
	Version   int
	// Statements is the SQLite script split at its top-level semicolons,
	// with every trigger kept whole. It runs in one transaction before the
	// server listens, unless one of the fields below is set.
	Statements []string
	// Chunked migrations run in chunks, and only the first of them before
	// the server listens.
	Chunked bool
	// Coded migrations are applied by Go code in place of the script.
	Coded bool
	// IndexOnly migrations create and drop plain indexes and nothing else.
	// An online upgrade builds them after the server listens.
	IndexOnly bool
}

// MigrationScripts lists every registered migration in the order a database
// applies them.
func MigrationScripts() []MigrationScript {
	ms := registered()
	out := make([]MigrationScript, 0, len(ms))
	for _, m := range ms {
		out = append(out, MigrationScript{
			Component: m.component, Version: m.version,
			Statements: topLevelStatements(m.sqlFor(SQLite)),
			Chunked:    m.sqliteChunk != nil,
			Coded:      m.sqliteApply != nil,
			IndexOnly:  len(onlineIndexOps(m)) != 0,
		})
	}
	return out
}

var createTriggerStatement = regexp.MustCompile(`(?is)^CREATE\s+(TEMP\s+|TEMPORARY\s+)?TRIGGER\b`)

// topLevelStatements is sqlStatements with the statements of each trigger
// put back together.
func topLevelStatements(script string) []string {
	pieces := sqlStatements(script)
	out := make([]string, 0, len(pieces))
	for i := 0; i < len(pieces); i++ {
		statement := pieces[i]
		if createTriggerStatement.MatchString(statement) {
			for i+1 < len(pieces) && !strings.EqualFold(pieces[i], "END") {
				i++
				statement += "; " + pieces[i]
			}
		}
		out = append(out, statement)
	}
	return out
}

package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
)

// Backfills of a migration that installs a derived structure.
//
// A migration that creates a table and fills it from the library in one
// statement holds the writer, before the server listens, for as long as the
// library is large. RegisterBackfill splits such a migration in two:
//
//   - The migration itself installs the schema (tables, indexes, the triggers
//     that keep the new structure current from then on) and nothing that
//     reads the library. Its script ends with BackfillPending(component),
//     which marks the backfill as owed.
//   - The backfill is a migration of a component of its own, applied in
//     chunks: before listening (offline) or after it (online upgrade, either
//     engine). A chunk replaces what it covers with what the library holds
//     now, so it is correct whatever the triggers wrote before it got there.
//
// A server that applied the migration in its older, inline form already has
// the structure filled and owes nothing: no mark was left for it, and the
// backfill is recorded on its first turn without reading anything.
//
// Readers of the structure ask Applied(ctx, db, component, 1) and, until it
// says yes, read what the previous release read. Nothing depends on a
// backfill component, so no other migration waits for it.

// backfillStart is the cursor a backfill's first chunk is called with when
// the migration that owes it was applied in this build's form.
const backfillStart = "pending"

// BackfillPending is the statement that marks the backfill component as
// owed. Put it at the end of the script of the migration whose structure the
// backfill fills, for each engine.
func BackfillPending(component string) string {
	return createMigrationProgress + `;
INSERT INTO schema_migration_progress(component,version,cursor) VALUES('` + component + `',1,'` + backfillStart + `')
 ON CONFLICT(component,version) DO NOTHING;
`
}

// BackfillChunk advances a backfill from cursor, "" at its start, by one
// bounded chunk in tx. It returns the cursor to continue from and whether
// the backfill is complete.
type BackfillChunk func(ctx context.Context, tx *sql.Tx, cursor string) (next string, done bool, err error)

// RegisterBackfill registers component/1 as the chunked backfill of the
// migration parent/version, for SQLite and PostgreSQL. Either function may
// be nil when the engine's migration fills the structure itself.
func RegisterBackfill(component, parent string, version int, sqlite, postgres BackfillChunk) {
	Register(component, 1, "")
	RegisterAfterVersion(component, 1, parent, version)
	wrap := func(chunk BackfillChunk) func(context.Context, *sql.Tx, string) (string, bool, error) {
		return func(ctx context.Context, tx *sql.Tx, cursor string) (string, bool, error) {
			switch {
			case chunk == nil, cursor == "":
				// Nothing is owed: the parent filled the structure inline,
				// or this engine's migration fills it itself.
				return cursor, true, nil
			case cursor == backfillStart:
				cursor = ""
			default:
				cursor = strings.TrimPrefix(cursor, "@")
			}
			next, done, err := chunk(ctx, tx, cursor)
			if err != nil || done {
				return next, done, err
			}
			if next == cursor {
				return "", false, fmt.Errorf("store: backfill %s did not advance its cursor %q", component, cursor)
			}
			// "" and "pending" mean something else to the wrapper.
			return "@" + next, false, nil
		}
	}
	RegisterSQLiteChunks(component, 1, wrap(sqlite))
	RegisterPostgresChunks(component, 1, wrap(postgres))
}

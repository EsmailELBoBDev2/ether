package pluginitems

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"fmt"
	"strings"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
)

func init() {
	store.RegisterLocalTable("plugin_shelf_admission_dependency")
}

const shelfAdmissionDependencyDDL = `
CREATE TABLE plugin_shelf_admission_dependency (
	library_id BIGINT NOT NULL, policy_hash TEXT NOT NULL, source TEXT NOT NULL, trigger_name TEXT NOT NULL,
	PRIMARY KEY(library_id,policy_hash,source)
);
`

// Attach maintenance to the physical tables read by the compiled policy.
// A dependency write rebuilds that policy in the writer's transaction. A
// failed SQL evaluation rolls the write back with its old generation intact.
func attachShelfAdmissionDependencies(ctx context.Context, tx *sql.Tx, d store.Dialect, library core.LibraryID, p shelfAdmissionProgram) error {
	predicate, err := store.PredicateDDL(d, p.where, p.args)
	if err != nil {
		return err
	}
	for _, source := range store.PredicateRelations(p.where) {
		if source == "plugin_items" || source == "plugin_item_fields" || source == "plugin_title_genres" {
			// These facts have the per-item updater in the plugin writer.
			continue
		}
		var physical bool
		query := "SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE type='table' AND name=?)"
		if d == store.Postgres {
			query = "SELECT EXISTS(SELECT 1 FROM pg_class WHERE oid=to_regclass(?) AND relkind IN ('r','p'))"
		}
		if err := tx.QueryRowContext(ctx, query, source).Scan(&physical); err != nil {
			return err
		}
		if !physical {
			continue // A CTE name or a table-valued function.
		}
		sum := sha256.Sum256([]byte(fmt.Sprintf("%d|%s|%s", library, p.hash, source)))
		name := fmt.Sprintf("plugin_admit_%x", sum[:12])
		scope := fmt.Sprintf("library_id=%d AND policy_hash='%s'", library, p.hash)
		body := "UPDATE plugin_shelf_admission_lock SET id=1 WHERE id=1;" +
			"DELETE FROM plugin_shelf_admission_facet WHERE " + scope + ";" +
			"DELETE FROM plugin_shelf_admission WHERE " + scope + ";" +
			"INSERT INTO plugin_shelf_admission(library_id,policy_hash," + shelfAdmissionColumns + ") SELECT i.library_id,'" + p.hash + "'," +
			shelfAdmissionProjection + " FROM plugin_items i WHERE i.library_id=" + fmt.Sprint(library) + " AND (" + predicate + ");" +
			shelfAdmissionFacetSelect + "a." + strings.ReplaceAll(scope, " AND ", " AND a.") + " AND f.v_text<>'';"
		demand := "EXISTS (SELECT 1 FROM plugin_shelf_admission_policy WHERE " + scope + ")"
		if d == store.Postgres {
			// Quote the full function body as one literal. An owner-defined
			// value containing a dollar quote cannot terminate the body.
			definition := "BEGIN IF " + demand + " THEN " + body + " END IF; RETURN NULL; END;"
			ddl := "CREATE OR REPLACE FUNCTION " + name + "() RETURNS trigger LANGUAGE plpgsql AS E'" +
				strings.NewReplacer("\\", "\\\\", "'", "''").Replace(definition) + "'; DROP TRIGGER IF EXISTS " + name + " ON " + source + "; CREATE TRIGGER " + name +
				" AFTER INSERT OR UPDATE OR DELETE ON " + source + " FOR EACH STATEMENT EXECUTE FUNCTION " + name + "();"
			if _, err := tx.ExecContext(ctx, ddl); err != nil {
				return err
			}
		} else {
			for i, event := range []string{"INSERT", "UPDATE", "DELETE"} {
				ddl := fmt.Sprintf("CREATE TRIGGER IF NOT EXISTS %s_%d AFTER %s ON %s WHEN %s BEGIN %s END;", name, i, event, source, demand, body)
				if _, err := tx.ExecContext(ctx, ddl); err != nil {
					return err
				}
			}
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO plugin_shelf_admission_dependency VALUES(?,?,?,?) ON CONFLICT DO NOTHING", library, p.hash, source, name); err != nil {
			return err
		}
	}
	return nil
}

func pruneShelfAdmissionDependencies(ctx context.Context, tx *sql.Tx, d store.Dialect) error {
	rows, err := tx.QueryContext(ctx, `SELECT source,trigger_name FROM plugin_shelf_admission_dependency x
		WHERE NOT EXISTS(SELECT 1 FROM plugin_shelf_admission_policy p WHERE p.library_id=x.library_id AND p.policy_hash=x.policy_hash)`)
	if err != nil {
		return err
	}
	var triggers [][2]string
	for rows.Next() {
		var trigger [2]string
		if err := rows.Scan(&trigger[0], &trigger[1]); err != nil {
			rows.Close()
			return err
		}
		triggers = append(triggers, trigger)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	for _, trigger := range triggers {
		source, name := trigger[0], trigger[1]
		if d == store.Postgres {
			if _, err := tx.ExecContext(ctx, "DROP TRIGGER IF EXISTS "+name+" ON "+source+"; DROP FUNCTION IF EXISTS "+name+"();"); err != nil {
				return err
			}
		} else {
			for i := range 3 {
				if _, err := tx.ExecContext(ctx, fmt.Sprintf("DROP TRIGGER IF EXISTS %s_%d", name, i)); err != nil {
					return err
				}
			}
		}
	}
	_, err = tx.ExecContext(ctx, `DELETE FROM plugin_shelf_admission_dependency AS x
		WHERE NOT EXISTS(SELECT 1 FROM plugin_shelf_admission_policy p WHERE p.library_id=x.library_id AND p.policy_hash=x.policy_hash)`)
	return err
}

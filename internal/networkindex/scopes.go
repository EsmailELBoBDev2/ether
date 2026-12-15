package networkindex

import (
	"context"
	"database/sql"
	"strings"

	"github.com/braedonsaunders/ether/internal/store"
)

// RegisterScope mirrors an existing physical library membership table.
// SQL identifiers and expressions here come only from package init calls.
func RegisterScope(component, table, scopePrefix, scopeColumn, predicate, watch string) {
	name := "network_index_links_" + component
	store.RegisterAfter(name, "network_index", component)
	scope := func(row string) string {
		return "'" + scopePrefix + ":'||CAST(" + row + "." + scopeColumn + " AS TEXT)"
	}
	active := func(row string) string { return strings.ReplaceAll(predicate, "$.", row+".") }
	backfill := "INSERT INTO network_index_links(key,scope) SELECT DISTINCT m.key," + scope("m") +
		" FROM " + table + " m WHERE " + active("m") + " ON CONFLICT(key,scope) DO NOTHING;"
	upsert := "INSERT INTO network_index_links(key,scope) SELECT NEW.key," + scope("NEW") +
		" WHERE " + active("NEW") + " ON CONFLICT(key,scope) DO NOTHING;"
	remove := "DELETE FROM network_index_links WHERE key=OLD.key AND scope=" + scope("OLD") +
		" AND NOT EXISTS(SELECT 1 FROM " + table + " m WHERE m.key=OLD.key AND m." + scopeColumn +
		"=OLD." + scopeColumn + " AND " + active("m") + ");"
	trigger := "a_network_scope_" + component
	store.Register(name, 1, backfill+
		"CREATE TRIGGER IF NOT EXISTS "+trigger+"_insert AFTER INSERT ON "+table+" BEGIN "+upsert+" END;"+
		"CREATE TRIGGER IF NOT EXISTS "+trigger+"_delete AFTER DELETE ON "+table+" BEGIN "+remove+" END;"+
		"CREATE TRIGGER IF NOT EXISTS "+trigger+"_update AFTER UPDATE OF "+watch+" ON "+table+" BEGIN "+remove+upsert+" END;")
	store.RegisterDialect(name, 1, store.Postgres, "LOCK TABLE "+table+" IN SHARE ROW EXCLUSIVE MODE;"+backfill+
		"CREATE FUNCTION "+trigger+"() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN "+
		"IF TG_OP<>'INSERT' THEN "+remove+" END IF; IF TG_OP<>'DELETE' THEN "+upsert+" END IF; RETURN NULL; END $$;"+
		"CREATE OR REPLACE TRIGGER "+trigger+" AFTER INSERT OR DELETE ON "+table+" FOR EACH ROW EXECUTE FUNCTION "+trigger+"();"+
		"CREATE OR REPLACE TRIGGER "+trigger+"_update AFTER UPDATE OF "+watch+" ON "+table+" FOR EACH ROW EXECUTE FUNCTION "+trigger+"();")
	store.RegisterRestore(name, func(context.Context, *sql.Tx) (func(context.Context, *sql.Tx) error, error) {
		return func(ctx context.Context, tx *sql.Tx) error {
			clear := "DELETE FROM network_index_links WHERE scope LIKE '" + scopePrefix + ":%'"
			if store.RestoreDialect(ctx) == store.Postgres {
				return store.RebuildPostgresRestoreTables(ctx, tx, []string{"network_index_links"}, clear, backfill)
			}
			if _, err := tx.ExecContext(ctx, clear); err != nil {
				return err
			}
			_, err := tx.ExecContext(ctx, backfill)
			return err
		}, nil
	}, "network_index_links")
}

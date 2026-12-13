package plugins

import (
	"context"
	"database/sql"

	"github.com/braedonsaunders/ether/internal/store"
)

const hostAccessRevisionSchema = `
CREATE TABLE plugin_host_access_revision(id INTEGER PRIMARY KEY CHECK(id=1), revision BIGINT NOT NULL);
INSERT INTO plugin_host_access_revision(id,revision) VALUES(1,1);`

func init() {
	// Authorization rows can be written by other nodes, older binaries and
	// callers outside Manager. Advance the revision in the data transaction.
	store.Register("plugins", 14, hostAccessRevisionSchema+`
CREATE TRIGGER plugin_host_access_install AFTER INSERT ON plugins_installed
BEGIN UPDATE plugin_host_access_revision SET revision=revision+1 WHERE id=1; END;
CREATE TRIGGER plugin_host_access_update AFTER UPDATE ON plugins_installed
BEGIN UPDATE plugin_host_access_revision SET revision=revision+1 WHERE id=1; END;
CREATE TRIGGER plugin_host_access_uninstall AFTER DELETE ON plugins_installed
BEGIN UPDATE plugin_host_access_revision SET revision=revision+1 WHERE id=1; END;
CREATE TRIGGER plugin_host_access_grant AFTER INSERT ON plugins_grants
BEGIN UPDATE plugin_host_access_revision SET revision=revision+1 WHERE id=1; END;
CREATE TRIGGER plugin_host_access_change_grants AFTER UPDATE ON plugins_grants
WHEN OLD.grants IS NOT NEW.grants OR OLD.plugin IS NOT NEW.plugin
BEGIN UPDATE plugin_host_access_revision SET revision=revision+1 WHERE id=1; END;
CREATE TRIGGER plugin_host_access_delete_grants AFTER DELETE ON plugins_grants
BEGIN UPDATE plugin_host_access_revision SET revision=revision+1 WHERE id=1; END;`)
	// Defer the shared row lock until commit. Install takes the grants and
	// installed row locks in the same transaction. KV and badge writes lock
	// the grants row with a no-op update and leave the revision alone.
	store.RegisterDialect("plugins", 14, store.Postgres, hostAccessRevisionSchema+`
CREATE FUNCTION plugin_host_access_bump() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  UPDATE plugin_host_access_revision SET revision=revision+1 WHERE id=1;
  RETURN NULL;
END;
$$;
CREATE CONSTRAINT TRIGGER plugin_host_access_install AFTER INSERT OR DELETE ON plugins_installed
DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION plugin_host_access_bump();
CREATE CONSTRAINT TRIGGER plugin_host_access_update AFTER UPDATE ON plugins_installed
DEFERRABLE INITIALLY DEFERRED FOR EACH ROW WHEN (OLD.* IS DISTINCT FROM NEW.*)
EXECUTE FUNCTION plugin_host_access_bump();
CREATE CONSTRAINT TRIGGER plugin_host_access_grant AFTER INSERT OR DELETE ON plugins_grants
DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION plugin_host_access_bump();
CREATE CONSTRAINT TRIGGER plugin_host_access_change_grants AFTER UPDATE ON plugins_grants
DEFERRABLE INITIALLY DEFERRED FOR EACH ROW WHEN (OLD.* IS DISTINCT FROM NEW.*)
EXECUTE FUNCTION plugin_host_access_bump();`)
	store.RegisterRestore("plugin_host_access_revision", restoreHostAccessRevision, "plugin_host_access_revision")
}

// Logical imports suspend triggers. Fence cached snapshots from either side
// of the restore by advancing past both the original and imported revisions.
func restoreHostAccessRevision(ctx context.Context, tx *sql.Tx) (func(context.Context, *sql.Tx) error, error) {
	var before int64
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(revision),0) FROM plugin_host_access_revision`).Scan(&before); err != nil {
		return nil, err
	}
	return func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO plugin_host_access_revision(id,revision) VALUES(1,?)
ON CONFLICT(id) DO UPDATE SET revision=CASE WHEN plugin_host_access_revision.revision>=excluded.revision
THEN plugin_host_access_revision.revision+1 ELSE excluded.revision END`, before+1)
		return err
	}, nil
}

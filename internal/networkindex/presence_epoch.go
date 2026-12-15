package networkindex

import (
	"context"
	"database/sql"

	"github.com/braedonsaunders/ether/internal/store"
)

const presenceEpochSchema = `
CREATE TABLE network_index_presence_epoch (
 id INTEGER PRIMARY KEY CHECK(id=1), generation BIGINT NOT NULL
);
INSERT INTO network_index_presence_epoch VALUES(1,1);`

const bumpPresenceEpoch = "UPDATE network_index_presence_epoch SET generation=generation+1 WHERE id=1"
const sqliteBumpChangedPresence = bumpPresenceEpoch + " AND changes()>0;"
const pgBumpChangedPresence = "IF FOUND THEN PERFORM network_presence_changed(); END IF;"

// Defer the shared generation write until commit. Projection triggers can
// still take title locks later in the same import transaction.
const pgPresenceEpoch = `
CREATE TABLE network_index_presence_pending (xid BIGINT PRIMARY KEY);
CREATE FUNCTION network_presence_changed() RETURNS void LANGUAGE plpgsql AS $$ BEGIN
 IF current_setting('ether.network_presence_changed', true) IS DISTINCT FROM 'on' THEN
  INSERT INTO network_index_presence_pending VALUES(txid_current());
  PERFORM set_config('ether.network_presence_changed', 'on', true);
 END IF;
END $$;
CREATE FUNCTION network_presence_commit() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
 ` + bumpPresenceEpoch + `;
 DELETE FROM network_index_presence_pending WHERE xid=NEW.xid;
 RETURN NULL;
END $$;
CREATE CONSTRAINT TRIGGER network_presence_commit AFTER INSERT ON network_index_presence_pending
 DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION network_presence_commit();
`

func presenceTitleTriggers(d store.Dialect) string {
	const title = " ON catalog_titles"
	const change = "(OLD.rating IS DISTINCT FROM NEW.rating OR OLD.year IS DISTINCT FROM NEW.year)"
	const member = "EXISTS (SELECT 1 FROM network_index_members WHERE key=NEW.key)"
	if d == store.SQLite {
		return "CREATE TRIGGER IF NOT EXISTS network_presence_title AFTER UPDATE OF rating,year" + title +
			" WHEN NEW.type='show' AND (OLD.rating IS NOT NEW.rating OR OLD.year IS NOT NEW.year) AND " + member + " BEGIN " + bumpPresenceEpoch + "; END;"
	}
	return postgresTriggerFunction("network_presence_title", "IF "+member+" THEN PERFORM network_presence_changed(); END IF;") +
		"CREATE OR REPLACE TRIGGER network_presence_title AFTER UPDATE OF rating,year" + title +
		" FOR EACH ROW WHEN (NEW.type='show' AND " + change + ") EXECUTE FUNCTION network_presence_title();"
}

func init() {
	const table = "network_index_presence_epoch"
	store.RegisterLocalTable(table)
	store.RegisterLocalTable("network_index_presence_pending")
	store.RegisterRestore(table, func(ctx context.Context, tx *sql.Tx) (func(context.Context, *sql.Tx) error, error) {
		var before int64
		if err := tx.QueryRowContext(ctx, "SELECT generation FROM "+table+" WHERE id=1").Scan(&before); err != nil {
			return nil, err
		}
		return func(ctx context.Context, tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, "INSERT INTO "+table+" VALUES(1,?) ON CONFLICT(id) DO UPDATE"+
				" SET generation=CASE WHEN "+table+".generation>=excluded.generation THEN "+table+".generation+1 ELSE excluded.generation END", before+1)
			return err
		}, nil
	}, table)
}

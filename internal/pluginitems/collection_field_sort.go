package pluginitems

import (
	"context"
	"database/sql"
	"strings"

	"github.com/braedonsaunders/ether/internal/store"
)

const collectionFieldDDL = `
CREATE TABLE IF NOT EXISTS plugin_collection_fields (
    collection_id BIGINT NOT NULL,
    library_id BIGINT NOT NULL,
    item_ref TEXT NOT NULL,
    field TEXT NOT NULL,
    v_int BIGINT NOT NULL,
    v_real DOUBLE PRECISION NOT NULL,
    PRIMARY KEY(collection_id,item_ref,field,v_int)
);
CREATE INDEX IF NOT EXISTS plugin_collection_field_int ON plugin_collection_fields(collection_id,library_id,field,v_int,item_ref);
CREATE INDEX IF NOT EXISTS plugin_collection_field_real ON plugin_collection_fields(collection_id,library_id,field,v_real,item_ref);
`

const collectionFieldInsert = `INSERT INTO plugin_collection_fields (collection_id,library_id,item_ref,field,v_int,v_real)
    SELECT r.collection_id,r.library_id,r.item_ref,NEW.field,NEW.v_int,NEW.v_real
    FROM plugin_collection_items r WHERE r.item_ref=NEW.item_ref AND NEW.v_text=''
    ON CONFLICT(collection_id,item_ref,field,v_int) DO UPDATE SET v_real=excluded.v_real,library_id=excluded.library_id;`

const collectionFieldDelete = `DELETE FROM plugin_collection_fields
    WHERE collection_id IN (SELECT collection_id FROM plugin_collection_items WHERE item_ref=OLD.item_ref)
    AND item_ref=OLD.item_ref AND field=OLD.field AND v_int=OLD.v_int AND OLD.v_text='';`

const collectionFieldRebuild = `INSERT INTO plugin_collection_fields (collection_id,library_id,item_ref,field,v_int,v_real)
    SELECT r.collection_id,r.library_id,f.item_ref,f.field,f.v_int,f.v_real
    FROM plugin_collection_items r CROSS JOIN plugin_item_fields f ON f.item_ref=r.item_ref AND f.v_text=''
    WHERE r.live=1`

func init() {
	const sqliteDDL = collectionFieldDDL + `
CREATE TRIGGER IF NOT EXISTS plugin_collection_field_insert AFTER INSERT ON plugin_item_fields
    WHEN NEW.v_text='' BEGIN ` + collectionFieldInsert + ` END;
CREATE TRIGGER IF NOT EXISTS plugin_collection_field_update AFTER UPDATE ON plugin_item_fields
    WHEN OLD.v_text='' OR NEW.v_text='' BEGIN ` + collectionFieldDelete + collectionFieldInsert + ` END;
CREATE TRIGGER IF NOT EXISTS plugin_collection_field_delete AFTER DELETE ON plugin_item_fields
    WHEN OLD.v_text='' BEGIN ` + collectionFieldDelete + ` END;
`
	pgDDL := strings.ReplaceAll(collectionFieldDDL, "item_ref TEXT", `item_ref TEXT COLLATE "C"`) + `
CREATE OR REPLACE FUNCTION plugin_sync_collection_field() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP <> 'INSERT' AND OLD.v_text='' THEN
        ` + collectionFieldDelete + `
    END IF;
    IF TG_OP <> 'DELETE' AND NEW.v_text='' THEN
        ` + collectionFieldInsert + `
    END IF;
    RETURN NULL;
END;
$$;
DROP TRIGGER IF EXISTS plugin_collection_field_sync ON plugin_item_fields;
CREATE TRIGGER plugin_collection_field_sync AFTER INSERT OR UPDATE OR DELETE ON plugin_item_fields
    FOR EACH ROW EXECUTE FUNCTION plugin_sync_collection_field();
`
	store.Register("pluginitems", 35, sqliteDDL)
	store.RegisterDialect("pluginitems", 35, store.Postgres, pgDDL)
	store.RegisterLocalTable("plugin_collection_fields")
	store.RegisterRestore("plugin_collection_fields", func(context.Context, *sql.Tx) (func(context.Context, *sql.Tx) error, error) {
		return func(ctx context.Context, tx *sql.Tx) error {
			if _, err := tx.ExecContext(ctx, `DELETE FROM plugin_collection_fields`); err != nil {
				return err
			}
			_, err := tx.ExecContext(ctx, collectionFieldRebuild)
			return err
		}, nil
	})
}

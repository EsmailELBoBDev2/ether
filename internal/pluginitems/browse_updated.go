package pluginitems

import "github.com/braedonsaunders/ether/internal/store"

func init() {
	store.Register("pluginitems", 53, `
CREATE INDEX plugin_items_updated_asc ON plugin_items(library_id, updated_at, item_ref);
CREATE INDEX plugin_items_updated_desc ON plugin_items(library_id, updated_at DESC, item_ref);
CREATE INDEX plugin_items_level_updated_asc ON plugin_items(library_id, level, updated_at, item_ref);
CREATE INDEX plugin_items_level_updated_desc ON plugin_items(library_id, level, updated_at DESC, item_ref);
CREATE INDEX plugin_items_parent_updated_asc ON plugin_items(library_id, parent_ref, updated_at, item_ref);
CREATE INDEX plugin_items_parent_updated_desc ON plugin_items(library_id, parent_ref, updated_at DESC, item_ref);
`)
}

const collectionUpdateTimeDDL = `
ALTER TABLE plugin_collection_items ADD COLUMN updated_at BIGINT NOT NULL DEFAULT 0;
UPDATE plugin_collection_items AS r SET updated_at=COALESCE(
    (SELECT i.updated_at FROM plugin_items i WHERE i.item_ref=r.source_ref), 0);
CREATE INDEX plugin_collection_updated_at_asc ON plugin_collection_items(collection_id, library_id, updated_at, item_ref) WHERE live=1;
CREATE INDEX plugin_collection_updated_at_desc ON plugin_collection_items(collection_id, library_id, updated_at DESC, item_ref) WHERE live=1;
`

const refreshCollectionUpdateTime = `UPDATE plugin_collection_items SET updated_at=NEW.updated_at WHERE source_ref=NEW.item_ref;`

func init() {
	store.RegisterDialect("pluginitems", 55, store.SQLite, collectionUpdateTimeDDL+`
CREATE TRIGGER plugin_collection_updated_at_insert AFTER INSERT ON plugin_items
WHEN EXISTS (SELECT 1 FROM plugin_collection_items WHERE source_ref=NEW.item_ref)
BEGIN `+refreshCollectionUpdateTime+` END;
CREATE TRIGGER plugin_collection_updated_at_change AFTER UPDATE OF updated_at ON plugin_items
WHEN OLD.updated_at<>NEW.updated_at
BEGIN `+refreshCollectionUpdateTime+` END;
`)
	store.RegisterDialect("pluginitems", 55, store.Postgres, collectionUpdateTimeDDL+`
CREATE FUNCTION plugin_sync_collection_updated_at() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP='INSERT' OR OLD.updated_at<>NEW.updated_at THEN
        `+refreshCollectionUpdateTime+`
    END IF;
    RETURN NULL;
END;
$$;
CREATE TRIGGER plugin_collection_updated_at_sync AFTER INSERT OR UPDATE OF updated_at ON plugin_items
    FOR EACH ROW EXECUTE FUNCTION plugin_sync_collection_updated_at();
`)
}

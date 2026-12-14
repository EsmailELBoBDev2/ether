package pluginitems

import (
	"fmt"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
)

func init() {
	const component = "pluginitems_rating_key_order"
	store.RegisterAfter(component, "pluginitems")
	// Ordinary items expose PluginKeyOffset+seq. A collection pick may
	// instead expose its part's own rating key, so index the resolved key.
	schema := fmt.Sprintf(`
CREATE INDEX plugin_items_library_seq ON plugin_items(library_id,seq);
CREATE INDEX plugin_items_parent_seq ON plugin_items(library_id,parent_ref,seq);
CREATE INDEX plugin_items_level_seq ON plugin_items(library_id,level,seq);
ALTER TABLE plugin_collection_items ADD COLUMN rating_key BIGINT NOT NULL DEFAULT 0;
UPDATE plugin_collection_items SET rating_key=CASE WHEN part_key>0 THEN part_key
    ELSE COALESCE((SELECT %d+i.seq FROM plugin_items i WHERE i.item_ref=plugin_collection_items.source_ref),0) END;
CREATE INDEX plugin_collection_rating_key_page ON plugin_collection_items(collection_id,library_id,rating_key) WHERE live=1;
`, core.PluginKeyOffset)
	// A picked item can disappear and later be synced with a new sequence.
	refresh := fmt.Sprintf(`UPDATE plugin_collection_items SET rating_key=%d+NEW.seq WHERE source_ref=NEW.item_ref AND part_key=0;`, core.PluginKeyOffset)
	store.Register(component, 1, schema+`
CREATE TRIGGER plugin_collection_rating_key_insert AFTER INSERT ON plugin_items
BEGIN `+refresh+` END;
`)
	store.RegisterDialect(component, 1, store.Postgres, schema+`
CREATE FUNCTION plugin_sync_collection_rating_key() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    `+refresh+`
    RETURN NULL;
END;
$$;
CREATE TRIGGER plugin_collection_rating_key_insert AFTER INSERT ON plugin_items
FOR EACH ROW EXECUTE FUNCTION plugin_sync_collection_rating_key();
`)
}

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

package pluginitems

import (
	"strings"

	"github.com/braedonsaunders/ether/internal/store"
)

// UPDATE OF tests the columns named in the statement. The WHEN predicate
// separately tests the stored values before maintenance touches derived rows.
func triggerColumnsChanged(pg bool, columns string) string {
	operator := " IS NOT "
	if pg {
		operator = " IS DISTINCT FROM "
	}
	comparisons := strings.Split(columns, ",")
	for i, column := range comparisons {
		column = strings.TrimSpace(column)
		comparisons[i] = "OLD." + column + operator + "NEW." + column
	}
	return strings.Join(comparisons, " OR ")
}

const numericFacetGuardMigrationVersion = 63

func init() {
	const columns = collectionItemSortColumns + ",rating_level"
	changed := triggerColumnsChanged(false, columns)
	store.Register("pluginitems", numericFacetGuardMigrationVersion, "SELECT 1;")
	store.RegisterDialect("pluginitems", numericFacetGuardMigrationVersion, store.SQLite,
		numericFacetTriggers(false, true)+`
DROP TRIGGER IF EXISTS plugin_collection_item_update;
CREATE TRIGGER plugin_collection_item_update AFTER UPDATE OF `+columns+` ON plugin_items
WHEN CASE WHEN (`+changed+`) THEN
	EXISTS(SELECT 1 FROM plugin_collection_items WHERE source_ref=OLD.item_ref)
	ELSE 0 END
BEGIN `+collectionEntryTallySubtract+updateCollectionEntry+collectionEntryTallyAdd+` END;
DROP TRIGGER IF EXISTS plugin_playlist_order_update;
CREATE TRIGGER plugin_playlist_order_update AFTER UPDATE OF `+columns+` ON plugin_items
WHEN `+changed+`
BEGIN `+updatePlaylistOrder+` END;
`)
}

// This SQLite-only migration narrows the update programs that are compiled
// into a single-column write and its downstream projection updates.
func init() {
	const version = 64
	store.Register("pluginitems", version, "SELECT 1;")
	store.RegisterDialect("pluginitems", version, store.SQLite,
		numericFacetTriggers(false, true, true)+sqliteCollectionItemUpdates()+
			sqliteCollectionFieldUpdates()+collectionFacetSchema(store.SQLite, true, true)+
			collectionRankSchema(store.SQLite, true, true, true))
}

func sqliteCollectionItemUpdates() string {
	const scopeCols = "library_id,level,parent_ref"
	const picked = "EXISTS(SELECT 1 FROM plugin_collection_items WHERE source_ref=OLD.item_ref)"
	scopeChanged := triggerColumnsChanged(false, scopeCols)
	var ddl strings.Builder
	ddl.WriteString(collectionDerivedTrigger(store.SQLite, "plugin_items", "UPDATE OF "+scopeCols,
		"collection_scope_update", "CASE WHEN ("+scopeChanged+") THEN "+picked+" ELSE 0 END",
		collectionEntryTallySubtract+updateCollectionEntry+collectionEntryTallyAdd))
	ddl.WriteString("DROP TRIGGER IF EXISTS plugin_collection_item_update;\nDROP TRIGGER IF EXISTS plugin_playlist_order_update;\n")
	for _, column := range strings.Split(collectionItemSortColumns+",rating_level", ",") {
		column = strings.TrimSpace(column)
		if strings.Contains(","+scopeCols+",", ","+column+",") {
			continue
		}
		changed := triggerColumnsChanged(false, column)
		ddl.WriteString(collectionDerivedTrigger(store.SQLite, "plugin_items", "UPDATE OF "+column,
			"playlist_"+column+"_update", changed,
			"UPDATE plugin_playlist_order SET "+column+"=NEW."+column+" WHERE member_ref=NEW.item_ref;"))
		when := changed + " AND NOT (" + scopeChanged + ")"
		where := "source_ref=NEW.item_ref"
		if column == "sort_title" || column == "idx" {
			where += " AND part_key=0"
		}
		ddl.WriteString(collectionDerivedTrigger(store.SQLite, "plugin_items", "UPDATE OF "+column,
			"collection_"+column+"_update", "CASE WHEN ("+when+") THEN "+picked+" ELSE 0 END",
			"UPDATE plugin_collection_items SET "+column+"=NEW."+column+" WHERE "+where+";"))
	}
	return ddl.String()
}

func sqliteCollectionFieldUpdates() string {
	const fieldTable = "plugin_item_fields"
	const keyColumns = "item_ref,field,v_text,v_int"
	keyChanged := triggerColumnsChanged(false, keyColumns)
	return "DROP TRIGGER IF EXISTS plugin_collection_field_update;\n" +
		collectionDerivedTrigger(store.SQLite, fieldTable, "UPDATE OF "+keyColumns, "collection_numeric_key_update",
			"(OLD.v_text='' OR NEW.v_text='') AND ("+keyChanged+")",
			collectionFieldDelete+collectionFieldInsert) +
		collectionDerivedTrigger(store.SQLite, fieldTable, "UPDATE OF v_real", "collection_numeric_real_update",
			"NEW.v_text='' AND OLD.v_real IS NOT NEW.v_real AND NOT ("+keyChanged+")", `
UPDATE plugin_collection_fields SET v_real=NEW.v_real
WHERE collection_id IN (SELECT collection_id FROM plugin_collection_items WHERE item_ref=NEW.item_ref)
	AND item_ref=NEW.item_ref AND field=NEW.field AND v_int=NEW.v_int;`)
}

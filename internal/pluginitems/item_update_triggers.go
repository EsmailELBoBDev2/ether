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

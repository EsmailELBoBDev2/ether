package networkindex

import (
	"context"
	"database/sql"

	"github.com/braedonsaunders/ether/internal/store"
)

const membershipBatchSchema = `
CREATE TABLE network_index_membership_bulk (id INTEGER PRIMARY KEY CHECK(id=1));
CREATE TABLE network_index_membership_pending (
 key INTEGER NOT NULL, scope TEXT NOT NULL, studio TEXT NOT NULL, eligible INTEGER NOT NULL,
 rating_rank INTEGER NOT NULL, released_ts INTEGER NOT NULL, added INTEGER NOT NULL,
 PRIMARY KEY(added,key,scope,studio)
) WITHOUT ROWID;`

const membershipBatchActive = "EXISTS (SELECT 1 FROM network_index_membership_bulk)"

func queueMembershipKeywords(row, added string) string {
	return "INSERT INTO network_index_membership_pending(key,scope,studio,eligible,rating_rank,released_ts,added)" +
		" SELECT " + row + ".key," + row + ".scope," + row + ".studio," + row + ".eligible," + row + ".rating_rank," +
		row + ".released_ts," + added + " WHERE EXISTS (SELECT 1 FROM catalog_keywords WHERE key=" + row + ".key);"
}

// BatchCatalogueMembershipChanges applies disjoint membership additions and
// removals in the caller's SQLite write transaction. The caller rolls back on
// any error. Stock SQLite connections continue to use the immediate triggers.
func BatchCatalogueMembershipChanges(ctx context.Context, tx *sql.Tx, apply func() error) error {
	if _, err := tx.ExecContext(ctx, "INSERT INTO network_index_membership_bulk VALUES(1)"); err != nil {
		return err
	}
	if err := apply(); err != nil {
		return err
	}
	dropLinks := keywordLinksDeleteFromMembers(store.SQLite, "(SELECT * FROM network_index_membership_pending WHERE added=0) m")
	addLinks := insertKeywordLinks + "SELECT " + keywordFold(store.SQLite, "k.keyword") + "," + keywordLinkMemberFields +
		" FROM network_index_membership_pending m CROSS JOIN catalog_keywords k" +
		" WHERE m.added=1 AND k.key=m.key AND k.keyword<>'' ORDER BY 1,2,3,4,5,6,7" + keywordLinkConflict
	_, err := tx.ExecContext(ctx, dropLinks+sqliteBumpChangedPresence+addLinks+sqliteBumpChangedPresence+
		"DELETE FROM network_index_membership_pending; DELETE FROM network_index_membership_bulk;")
	return err
}

func init() {
	store.RegisterLocalTable("network_index_membership_bulk")
	store.RegisterLocalTable("network_index_membership_pending")
}

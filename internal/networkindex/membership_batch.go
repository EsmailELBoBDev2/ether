package networkindex

import (
	"context"
	"database/sql"
	"encoding/json"

	"github.com/braedonsaunders/ether/internal/store"
)

const membershipBatchSchema = `
CREATE TABLE network_index_membership_bulk (id INTEGER PRIMARY KEY CHECK(id=1), fresh INTEGER NOT NULL);
CREATE TABLE network_index_membership_pending (
 key INTEGER NOT NULL, scope TEXT NOT NULL, studio TEXT NOT NULL, eligible INTEGER NOT NULL,
 rating_rank INTEGER NOT NULL, released_ts INTEGER NOT NULL, added INTEGER NOT NULL,
 PRIMARY KEY(added,key,scope,studio)
) WITHOUT ROWID;
CREATE TABLE network_index_saved_pending (
 keyword TEXT NOT NULL, scope TEXT NOT NULL, studio TEXT NOT NULL, eligible INTEGER NOT NULL,
 rating_rank INTEGER NOT NULL, score REAL NOT NULL, released_ts INTEGER NOT NULL, key INTEGER NOT NULL,
 delta INTEGER NOT NULL, PRIMARY KEY(delta,key,scope,studio,keyword)
) WITHOUT ROWID;`

const membershipBatchActive = "EXISTS (SELECT 1 FROM network_index_membership_bulk)"
const freshSQLiteProjection = "EXISTS (SELECT 1 FROM network_index_membership_bulk WHERE fresh=1)"
const freshPGProjection = "current_setting('ether.network_projection_bulk',true) IS NOT DISTINCT FROM 'on'"
const postgresSkipFresh = "IF " + freshPGProjection + " THEN RETURN NULL; END IF;"
const pendingMembers = "network_index_membership_pending"

func queueMembershipKeywords(row, added string) string {
	return "INSERT INTO " + pendingMembers + "(key,scope,studio,eligible,rating_rank,released_ts,added)" +
		" SELECT " + row + ".key," + row + ".scope," + row + ".studio," + row + ".eligible," + row + ".rating_rank," +
		row + ".released_ts," + added + " WHERE EXISTS (SELECT 1 FROM catalog_keywords WHERE key=" + row + ".key);"
}

// BatchCatalogueMembershipChanges applies disjoint additions and removals in
// the caller's SQLite write transaction. The caller rolls back on error.
func BatchCatalogueMembershipChanges(ctx context.Context, tx *sql.Tx, apply func() error) error {
	if err := BeginSQLitePresenceBatch(ctx, tx); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO network_index_membership_bulk VALUES(1,0)"); err != nil {
		return err
	}
	if err := apply(); err != nil {
		return err
	}
	if err := flushSQLiteMembership(ctx, tx, true); err != nil {
		return err
	}
	return EndSQLitePresenceBatch(ctx, tx)
}

// BeginFreshSQLiteTitles suppresses keyword maintenance while the write
// transaction creates titles. Before their primary rows exist they have no links.
func BeginFreshSQLiteTitles(ctx context.Context, tx *sql.Tx) (context.Context, error) {
	_, err := tx.ExecContext(ctx, "INSERT INTO network_index_membership_bulk VALUES(1,1)")
	return store.WithSQLiteInsertBatchOwner(ctx, "catalog_keywords"), err
}

const postgresBatchKeys = "json_array_elements_text(CAST(? AS JSON)) k(value)"

// BeginFreshPostgresKeywords runs after the primary upserts have locked their
// titles. A concurrent inserter or a surviving raw keyword may have populated
// an expected-new title, so batch only after checking the locked rows' inputs.
func BeginFreshPostgresKeywords(ctx context.Context, tx *sql.Tx, keys []int64) (bool, error) {
	payload, err := json.Marshal(keys)
	if err != nil {
		return false, err
	}
	const keysSQL = "SELECT CAST(k.value AS BIGINT) FROM " + postgresBatchKeys
	if _, err := tx.ExecContext(ctx, "SELECT key FROM catalog_titles WHERE key IN ("+keysSQL+") ORDER BY key FOR NO KEY UPDATE", string(payload)); err != nil {
		return false, err
	}
	var existing bool
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM "+postgresBatchKeys+
		" CROSS JOIN LATERAL (SELECT 1 FROM catalog_keywords WHERE key=CAST(k.value AS BIGINT) LIMIT 1) q)", string(payload)).Scan(&existing); err != nil || existing {
		return false, err
	}
	_, err = tx.ExecContext(ctx, "SELECT set_config('ether.network_projection_bulk','on',true)")
	return err == nil, err
}

// FinishFreshTitleBatch projects the new keys after their studios, genres and
// keywords have all been written. It restores immediate maintenance before
// other transaction callbacks run.
func FinishFreshTitleBatch(ctx context.Context, tx *sql.Tx, dialect store.Dialect, keys []int64) error {
	payload, err := json.Marshal(keys)
	if err != nil {
		return err
	}
	if dialect == store.Postgres {
		const members = "(SELECT m.* FROM " + postgresBatchKeys +
			" JOIN network_index_members m ON m.key=CAST(k.value AS BIGINT)) m"
		result, err := tx.ExecContext(ctx, keywordLinksFromMembers(dialect, members), string(payload))
		if err != nil {
			return err
		}
		n, err := result.RowsAffected()
		if err != nil {
			return err
		}
		finish := "SELECT set_config('ether.network_projection_bulk','off',true)"
		if n > 0 {
			if _, err := tx.ExecContext(ctx, addMemberKeywords(dialect, members), string(payload)); err != nil {
				return err
			}
			finish += ",network_presence_changed()"
		}
		_, err = tx.ExecContext(ctx, finish)
		return err
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO "+pendingMembers+" SELECT m.key,m.scope,m.studio,m.eligible,m.rating_rank,m.released_ts,1"+
		" FROM json_each(?) k CROSS JOIN network_index_members m WHERE m.key=k.value", string(payload)); err != nil {
		return err
	}
	return flushSQLiteMembership(ctx, tx, false)
}

func flushSQLiteMembership(ctx context.Context, tx *sql.Tx, removing bool) error {
	const pending = "network_index_saved_pending"
	const memberColumns = keywordDims + ",score,released_ts,key"
	const removeMembers = "DELETE FROM network_index_keyword_members WHERE (key,scope,studio) IN" +
		" (SELECT key,scope,studio FROM " + pendingMembers + " WHERE added=0);"
	var statements string
	if removing {
		statements = keywordLinksDeleteFromMembers(store.SQLite, "(SELECT * FROM "+pendingMembers+" WHERE added=0) m") + sqliteBumpChangedPresence +
			"INSERT INTO " + pending + " SELECT " + memberColumns + ",-1 FROM network_index_keyword_members" +
			" WHERE (key,scope,studio) IN (SELECT key,scope,studio FROM " + pendingMembers + " WHERE added=0);"
	}
	statements += insertKeywordLinks + "SELECT " + keywordFold(store.SQLite, "k.keyword") + "," + keywordLinkMemberFields +
		" FROM " + pendingMembers + " m CROSS JOIN catalog_keywords k" +
		" WHERE m.added=1 AND k.key=m.key AND k.keyword<>'' ORDER BY 1,2,3,4,5,6,7" + keywordLinkConflict + sqliteBumpChangedPresence +
		"INSERT INTO " + pending + " SELECT DISTINCT w.keyword," + memberKeywordFields + ",1" +
		" FROM network_index_keywords w CROSS JOIN " + pendingMembers + " q JOIN network_index_members m" +
		" ON m.key=q.key AND m.scope=q.scope AND m.studio=q.studio" +
		" WHERE q.added=1 AND EXISTS (SELECT 1 FROM network_index_keyword_links k" +
		" WHERE k.keyword=w.keyword AND k.scope=m.scope AND k.studio=m.studio AND k.eligible=m.eligible" +
		" AND k.rating_rank=m.rating_rank AND k.released_ts=m.released_ts AND k.key=m.key);"
	statements += "INSERT INTO network_index_keyword_counts(" + keywordDims + ",titles) SELECT " + keywordDims +
		",SUM(delta) FROM " + pending + " GROUP BY " + keywordDims + " HAVING SUM(delta)<>0" + countKeywordUpsert +
		keywordGenreInsert + "SELECT " + keywordGenreDims + ",SUM(delta) FROM (" +
		"SELECT DISTINCT " + keywordDims + ",LOWER(g.genre) AS genre,m.key,m.delta FROM " + pending + keywordGenresJoin +
		") x GROUP BY " + keywordGenreDims + " HAVING SUM(delta)<>0" + keywordGenreUpsert
	if removing {
		statements += removeMembers +
			countKeywordDelete + " AND (" + keywordDims + ") IN (SELECT " + keywordDims + " FROM " + pending + " WHERE delta=-1);" +
			"DELETE FROM " + keywordGenreTable + " WHERE titles=0 AND (" + keywordDims + ") IN (SELECT " +
			keywordDims + " FROM " + pending + " WHERE delta=-1);"
	}
	statements += insertKeywordMembers + "SELECT " + memberColumns + " FROM " + pending + " WHERE delta=1;" +
		"DELETE FROM " + pending + "; DELETE FROM " + pendingMembers + "; DELETE FROM network_index_membership_bulk;"
	_, err := tx.ExecContext(ctx, statements)
	return err
}

func init() {
	store.RegisterLocalTable("network_index_membership_bulk")
	store.RegisterLocalTable(pendingMembers)
	store.RegisterLocalTable("network_index_saved_pending")
}

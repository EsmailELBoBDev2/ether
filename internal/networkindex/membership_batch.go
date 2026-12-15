package networkindex

import (
	"context"
	"database/sql"
	"encoding/json"

	"github.com/braedonsaunders/ether/internal/store"
)

const membershipBatchSchema = `
CREATE TABLE network_index_membership_bulk (id INTEGER PRIMARY KEY CHECK(id=1), fresh INTEGER NOT NULL);
CREATE TABLE network_index_saved_pending (
 keyword TEXT NOT NULL, scope TEXT NOT NULL, studio TEXT NOT NULL, eligible INTEGER NOT NULL,
 rating_rank INTEGER NOT NULL, score REAL NOT NULL, released_ts INTEGER NOT NULL, key INTEGER NOT NULL,
 delta INTEGER NOT NULL, PRIMARY KEY(delta,key,scope,studio,keyword)
) WITHOUT ROWID;`

const membershipBatchActive = "EXISTS (SELECT 1 FROM network_index_membership_bulk)"
const freshSQLiteProjection = "EXISTS (SELECT 1 FROM network_index_membership_bulk WHERE fresh=1)"
const savedPending = "network_index_saved_pending"
const savedMemberColumns = keywordDims + ",score,released_ts,key"

// BatchCatalogueMembershipChanges applies disjoint additions and removals in
// the caller's SQLite write transaction. The caller rolls back on error.
func BatchCatalogueMembershipChanges(ctx context.Context, tx *sql.Tx, scope string, added, removed []int64, apply func() error) error {
	if err := BeginSQLitePresenceBatch(ctx, tx); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO network_index_membership_bulk VALUES(1,0)"); err != nil {
		return err
	}
	if err := apply(); err != nil {
		return err
	}
	if len(removed) > 0 {
		payload, err := json.Marshal(removed)
		if err != nil {
			return err
		}
		const removedColumns = "v.keyword,v.scope,v.studio,v.eligible,v.rating_rank,v.score,v.released_ts,v.key"
		if _, err := tx.ExecContext(ctx, "INSERT INTO "+savedPending+" SELECT "+removedColumns+",-1"+
			" FROM json_each(?) q CROSS JOIN network_index_keyword_members v WHERE v.key=q.value AND v.scope=?", string(payload), scope); err != nil {
			return err
		}
	}
	if err := stageSQLiteSavedKeywords(ctx, tx, scope, added); err != nil {
		return err
	}
	if err := flushSQLiteSavedKeywords(ctx, tx, len(removed) > 0); err != nil {
		return err
	}
	return EndSQLitePresenceBatch(ctx, tx)
}

// BeginFreshSQLiteTitles suppresses keyword maintenance while the write
// transaction creates titles. Before their primary rows exist they have no links.
func BeginFreshSQLiteTitles(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, "INSERT INTO network_index_membership_bulk VALUES(1,1)")
	return err
}

// FinishFreshSQLiteTitles projects the watched terms after their source
// facets have been written, then restores immediate maintenance.
func FinishFreshSQLiteTitles(ctx context.Context, tx *sql.Tx, keys []int64) error {
	if err := stageSQLiteSavedKeywords(ctx, tx, "", keys); err != nil {
		return err
	}
	if err := flushSQLiteSavedKeywords(ctx, tx, false); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, sqliteMarkPresence)
	return err
}

func stageSQLiteSavedKeywords(ctx context.Context, tx *sql.Tx, scope string, keys []int64) error {
	if len(keys) == 0 {
		return nil
	}
	payload, err := json.Marshal(keys)
	if err != nil {
		return err
	}
	args := []any{string(payload)}
	query := "INSERT INTO " + savedPending + " SELECT w.keyword," + memberKeywordFields + ",1" +
		" FROM network_index_keywords w CROSS JOIN json_each(?) q CROSS JOIN network_index_members m" +
		" WHERE m.key=q.value"
	if scope != "" {
		query += " AND m.scope=?"
		args = append(args, scope)
	}
	// Seek the existing (folded keyword, key) index for ASCII terms. The
	// built-in Unicode fallback also supports rows written by stock SQLite.
	query += " AND (EXISTS (SELECT 1 FROM catalog_keywords k WHERE LOWER(k.keyword)=w.keyword AND k.key=m.key)" +
		" OR EXISTS (SELECT 1 FROM catalog_keywords k" +
		" WHERE k.key=m.key AND k.keyword GLOB '" + store.SQLiteNonASCIIGlob + "' AND " + keywordFold(store.SQLite, "k.keyword") + "=w.keyword))"
	_, err = tx.ExecContext(ctx, query, args...)
	return err
}

func flushSQLiteSavedKeywords(ctx context.Context, tx *sql.Tx, removing bool) error {
	const pending = savedPending
	const memberColumns = savedMemberColumns
	const removeMembers = "DELETE FROM network_index_keyword_members WHERE (keyword,scope,studio,eligible,rating_rank,released_ts,key) IN" +
		" (SELECT keyword,scope,studio,eligible,rating_rank,released_ts,key FROM " + pending + " WHERE delta=-1);"
	statements := "INSERT INTO network_index_keyword_counts(" + keywordDims + ",titles) SELECT " + keywordDims +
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
		"DELETE FROM " + pending + "; DELETE FROM network_index_membership_bulk;"
	_, err := tx.ExecContext(ctx, statements)
	return err
}

func init() {
	store.RegisterLocalTable("network_index_membership_bulk")
	store.RegisterLocalTable("network_index_saved_pending")
}

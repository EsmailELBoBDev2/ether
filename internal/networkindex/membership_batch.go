package networkindex

import (
	"context"
	"database/sql"
	"encoding/json"

	"github.com/braedonsaunders/ether/internal/store"
)

const membershipBatchSchema = `
CREATE TABLE network_index_membership_bulk (id INTEGER PRIMARY KEY CHECK(id=1), fresh INTEGER NOT NULL);
CREATE TABLE network_index_title_dirty (key INTEGER PRIMARY KEY);
CREATE TABLE network_index_saved_pending (
 keyword TEXT NOT NULL, scope TEXT NOT NULL, studio TEXT NOT NULL, eligible INTEGER NOT NULL,
 rating_rank INTEGER NOT NULL, score REAL NOT NULL, released_ts INTEGER NOT NULL, key INTEGER NOT NULL,
 delta INTEGER NOT NULL, PRIMARY KEY(delta,key,scope,studio,keyword)
) WITHOUT ROWID;`

const membershipBatchActive = "EXISTS (SELECT 1 FROM network_index_membership_bulk)"
const titleBatchSQLite = "EXISTS (SELECT 1 FROM network_index_membership_bulk WHERE fresh<>0)"
const savedPending = "network_index_saved_pending"
const savedMemberColumns = keywordDims + ",score,released_ts,key"

const titleBatchPG = "current_setting('ether.network_title_batch',true) IS NOT DISTINCT FROM 'on'"
const pgSkipTitleBatch = "IF " + titleBatchPG + " THEN RETURN NULL; END IF;"
const sqliteKeys = "WITH keys AS MATERIALIZED (SELECT q.value AS key FROM json_each(?) q) "
const pgKeys = "WITH keys AS MATERIALIZED (SELECT CAST(q.value AS BIGINT) AS key FROM json_array_elements_text(CAST(? AS JSON)) q(value)) "
const keyedStudios = " FROM keys q CROSS JOIN catalog_titles t ON t.key=q.key CROSS JOIN catalog_studios s ON s.key=t.key"
const pgKeyedStudios = " FROM keys q CROSS JOIN LATERAL (SELECT * FROM catalog_titles t WHERE t.key=q.key OFFSET 0) t" +
	" CROSS JOIN LATERAL (SELECT s.studio FROM catalog_studios s WHERE s.key=q.key OFFSET 0) s"
const sqliteKeyedMembers = "network_index_members m INDEXED BY sqlite_autoindex_network_index_members_1"
const sqliteKeyedSavedMembers = "network_index_keyword_members m INDEXED BY network_index_keyword_member_key"
const rowsByKeys = "(SELECT m.* FROM keys q CROSS JOIN " + sqliteKeyedMembers + " WHERE m.key=q.key) m"

// BatchCatalogueMembershipChanges handles an already-computed indexed diff.
func BatchCatalogueMembershipChanges(ctx context.Context, tx *sql.Tx, scope string, added, removed []int64, apply func() error) error {
	if err := BeginSQLitePresenceBatch(ctx, tx); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO network_index_membership_bulk VALUES(1,0)"); err != nil {
		return err
	}
	if err := removeSQLiteProjection(ctx, tx, scope, removed); err != nil {
		return err
	}
	if err := execSQLiteKeys(ctx, tx, removed, "DELETE FROM network_index_links WHERE key IN (SELECT q.key FROM keys q) AND scope=?", scope); err != nil {
		return err
	}
	if err := apply(); err != nil {
		return err
	}
	if err := execSQLiteKeys(ctx, tx, added, "INSERT INTO network_index_links(key,scope) SELECT q.key,? FROM keys q", scope); err != nil {
		return err
	}
	if err := execSQLiteKeys(ctx, tx, added, projection+"SELECT DISTINCT ?,LOWER(s.studio),"+memberData+
		keyedStudios+" WHERE "+networkTitle+" AND s.studio<>''", scope); err != nil {
		return err
	}
	if err := addSQLiteProjection(ctx, tx, scope, added); err != nil {
		return err
	}
	if err := endSQLiteProjection(ctx, tx); err != nil {
		return err
	}
	return EndSQLitePresenceBatch(ctx, tx)
}

// PostgreSQL clears the old projection while its source facets are still
// available. SQLite retains the old projected facets and tracks changed keys.
func BeginTitleBatch(ctx context.Context, tx *sql.Tx, dialect store.Dialect, keys []int64, fresh bool) error {
	if dialect == store.Postgres {
		payload, err := json.Marshal(keys)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, pgKeys+"SELECT t.key FROM catalog_titles t JOIN keys q ON q.key=t.key ORDER BY t.key FOR NO KEY UPDATE OF t", string(payload)); err != nil {
			return err
		}
		const deleteMembers = "DELETE FROM network_index_members WHERE ctid=ANY(ARRAY(" +
			"SELECT hit.ctid FROM keys q CROSS JOIN LATERAL (SELECT m.ctid FROM network_index_members m WHERE m.key=q.key OFFSET 0) hit))"
		if _, err := tx.ExecContext(ctx, pgKeys+deleteMembers, string(payload)); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, "SELECT set_config('ether.network_title_batch','on',true)")
		return err
	}
	mode := 1
	if fresh {
		mode = 2
	}
	_, err := tx.ExecContext(ctx, "INSERT INTO network_index_membership_bulk VALUES(1,?)", mode)
	return err
}

func FinishTitleBatch(ctx context.Context, tx *sql.Tx, dialect store.Dialect, keys []int64, fresh bool) error {
	if dialect == store.Postgres {
		insert := projection + memberRowsFrom(pgKeyedStudios, "", "") + ";"
		payload, err := json.Marshal(keys)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "SELECT set_config('ether.network_title_batch','off',true),network_presence_changed()"); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, pgKeys+insert, string(payload))
		return err
	}
	dirty := keys
	if !fresh {
		dirty = nil
		rows, err := tx.QueryContext(ctx, "SELECT key FROM network_index_title_dirty")
		if err != nil {
			return err
		}
		for rows.Next() {
			var key int64
			if err := rows.Scan(&key); err != nil {
				rows.Close()
				return err
			}
			dirty = append(dirty, key)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		if err := rows.Close(); err != nil {
			return err
		}
		if len(dirty) == 0 {
			_, err := tx.ExecContext(ctx, "DELETE FROM network_index_membership_bulk")
			return err
		}
		if err := removeSQLiteProjection(ctx, tx, "", dirty); err != nil {
			return err
		}
	}
	insert := projection + memberRowsFrom(keyedStudios, "", "") + ";"
	if err := execSQLiteKeys(ctx, tx, dirty, insert); err != nil {
		return err
	}
	if err := addSQLiteProjection(ctx, tx, "", dirty); err != nil {
		return err
	}
	return endSQLiteProjection(ctx, tx)
}

func execSQLiteKeys(ctx context.Context, tx *sql.Tx, keys []int64, query string, args ...any) error {
	if len(keys) == 0 {
		return nil
	}
	payload, err := json.Marshal(keys)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, sqliteKeys+query, append([]any{string(payload)}, args...)...)
	return err
}

func sqliteProjectionScope(scope string) (string, []any) {
	if scope != "" {
		return " AND m.scope=?", []any{scope}
	}
	return "", nil
}

func removeSQLiteProjection(ctx context.Context, tx *sql.Tx, scope string, keys []int64) error {
	if len(keys) == 0 {
		return nil
	}
	restrict, args := sqliteProjectionScope(scope)
	const oldColumns = "m.keyword,m.scope,m.studio,m.eligible,m.rating_rank,m.score,m.released_ts,m.key"
	if err := execSQLiteKeys(ctx, tx, keys, "INSERT INTO "+savedPending+" SELECT "+oldColumns+
		",-1 FROM keys q CROSS JOIN "+sqliteKeyedSavedMembers+" WHERE m.key=q.key"+restrict, args...); err != nil {
		return err
	}
	if err := flushSQLiteSavedKeywords(ctx, tx, true); err != nil {
		return err
	}
	if err := updateSQLiteCounts(ctx, tx, scope, keys, "-COUNT(*)"); err != nil {
		return err
	}
	for _, table := range []string{
		"network_index_facets AS m INDEXED BY sqlite_autoindex_network_index_facets_1",
		"network_index_rule_facts AS m INDEXED BY network_index_rule_facts_key",
		"network_index_members AS m INDEXED BY sqlite_autoindex_network_index_members_1",
	} {
		if err := execSQLiteKeys(ctx, tx, keys, "DELETE FROM "+table+" WHERE m.key IN (SELECT q.key FROM keys q)"+restrict, args...); err != nil {
			return err
		}
	}
	return nil
}

func updateSQLiteCounts(ctx context.Context, tx *sql.Tx, scope string, keys []int64, delta string) error {
	restrict, args := sqliteProjectionScope(scope)
	const dims = "scope,studio,eligible,rating_rank"
	const fields = "m.scope,m.studio,m.eligible,m.rating_rank"
	from := " FROM keys q CROSS JOIN " + sqliteKeyedMembers + " WHERE m.key=q.key" + restrict
	if err := execSQLiteKeys(ctx, tx, keys, "INSERT INTO network_index_counts("+dims+",titles) SELECT "+fields+","+delta+
		from+" GROUP BY "+fields+" ON CONFLICT("+dims+") DO UPDATE SET titles=network_index_counts.titles+excluded.titles", args...); err != nil {
		return err
	}
	if delta != "COUNT(*)" {
		return execSQLiteKeys(ctx, tx, keys, "DELETE FROM network_index_counts WHERE titles=0 AND ("+dims+
			") IN (SELECT "+fields+from+")", args...)
	}
	return nil
}

func addSQLiteProjection(ctx context.Context, tx *sql.Tx, scope string, keys []int64) error {
	if len(keys) == 0 {
		return nil
	}
	restrict, args := sqliteProjectionScope(scope)
	if err := updateSQLiteCounts(ctx, tx, scope, keys, "COUNT(*)"); err != nil {
		return err
	}
	// Scope membership has two facet arms and six fact arms. Bind the
	// scope once in a CTE shared by all of them.
	members := rowsByKeys
	if restrict != "" {
		members = "(SELECT m.* FROM keys q CROSS JOIN " + sqliteKeyedMembers + " WHERE m.key=q.key AND m.scope=(SELECT s.scope FROM batch_scope s)) m"
	}
	for _, query := range []string{facetMembers(members, "LOWER"), insertRuleFacts(ruleFacts, members, "1=1")} {
		if restrict != "" {
			// The keys CTE is already present in execSQLiteKeys.
			query = ", batch_scope(scope) AS (VALUES (?)) " + query
		}
		if err := execSQLiteKeys(ctx, tx, keys, query, args...); err != nil {
			return err
		}
	}
	if err := stageSQLiteSavedKeywords(ctx, tx, scope, keys); err != nil {
		return err
	}
	return flushSQLiteSavedKeywords(ctx, tx, false)
}

func endSQLiteProjection(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, "DELETE FROM network_index_title_dirty; DELETE FROM network_index_membership_bulk; "+sqliteMarkPresence+";")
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
		" FROM network_index_keywords w CROSS JOIN json_each(?) q CROSS JOIN " + sqliteKeyedMembers +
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
	genres := pending + keywordGenresJoin
	genreValue := "LOWER(g.genre)"
	if removing {
		genres = pending + " m CROSS JOIN network_index_facets g INDEXED BY sqlite_autoindex_network_index_facets_1" +
			" WHERE g.key=m.key AND g.scope=m.scope AND g.studio=m.studio AND g.genre<>''"
		genreValue = "g.genre"
	}
	const dimsFromMember = "m.keyword,m.scope,m.studio,m.eligible,m.rating_rank"
	statements := "INSERT INTO network_index_keyword_counts(" + keywordDims + ",titles) SELECT " + keywordDims +
		",SUM(delta) FROM " + pending + " GROUP BY " + keywordDims + " HAVING SUM(delta)<>0" + countKeywordUpsert +
		keywordGenreInsert + "SELECT " + keywordGenreDims + ",SUM(delta) FROM (" +
		"SELECT DISTINCT " + dimsFromMember + "," + genreValue + " AS genre,m.key,m.delta FROM " + genres +
		") x GROUP BY " + keywordGenreDims + " HAVING SUM(delta)<>0" + keywordGenreUpsert
	if removing {
		statements += removeMembers +
			countKeywordDelete + " AND (" + keywordDims + ") IN (SELECT " + keywordDims + " FROM " + pending + " WHERE delta=-1);" +
			"DELETE FROM " + keywordGenreTable + " WHERE titles=0 AND (" + keywordDims + ") IN (SELECT " +
			keywordDims + " FROM " + pending + " WHERE delta=-1);"
	}
	statements += insertKeywordMembers + "SELECT " + memberColumns + " FROM " + pending + " WHERE delta=1;" +
		"DELETE FROM " + pending + ";"
	_, err := tx.ExecContext(ctx, statements)
	return err
}

func init() {
	store.RegisterLocalTable("network_index_membership_bulk")
	store.RegisterLocalTable("network_index_title_dirty")
	store.RegisterLocalTable("network_index_saved_pending")
}

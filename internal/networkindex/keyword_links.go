package networkindex

import (
	"context"
	"database/sql"

	"github.com/braedonsaunders/ether/internal/store"
)

const keywordLinkColumns = "keyword,scope,studio,eligible,rating_rank,released_ts,key"
const keywordLinkMemberFields = "m.scope,m.studio,m.eligible,m.rating_rank,m.released_ts,m.key"
const insertKeywordLinks = "INSERT INTO network_index_keyword_links(" + keywordLinkColumns + ") "
const keywordLinkConflict = " ON CONFLICT DO NOTHING;"

func keywordLinkSchema(d store.Dialect) string {
	schema := `
CREATE TABLE network_index_keyword_links (
 keyword TEXT NOT NULL, scope TEXT NOT NULL, studio TEXT NOT NULL,
 eligible BIGINT NOT NULL, rating_rank BIGINT NOT NULL, released_ts BIGINT NOT NULL,
 key BIGINT NOT NULL, PRIMARY KEY(keyword,scope,studio,eligible,rating_rank,released_ts,key)
)`
	if d == store.SQLite {
		schema += ` WITHOUT ROWID;
CREATE TABLE network_index_keyword_bulk (id INTEGER PRIMARY KEY CHECK(id=1));
CREATE TABLE network_index_keyword_pending (key INTEGER PRIMARY KEY);`
		return schema
	}
	return schema + ";"
}

// Links have one search index, their primary key. For changes the source
// tables supply the other side of the primary key, so no reverse index is
// needed on every keyword write.
func keywordLinksFromMembers(d store.Dialect, members string) string {
	return insertKeywordLinks + "SELECT " + keywordFold(d, "k.keyword") + "," + keywordLinkMemberFields +
		" FROM " + members + " JOIN catalog_keywords k ON k.key=m.key WHERE k.keyword<>''" + keywordLinkConflict
}

func keywordLinksFromKeywords(d store.Dialect, source string) string {
	return insertKeywordLinks + "SELECT " + keywordFold(d, "k.keyword") + "," + keywordLinkMemberFields +
		" FROM " + source + " JOIN network_index_members m ON m.key=k.key WHERE k.keyword<>''" + keywordLinkConflict
}

func keywordLinksDeleteFromMembers(d store.Dialect, members string) string {
	return "DELETE FROM network_index_keyword_links WHERE (" + keywordLinkColumns + ") IN (SELECT " +
		keywordFold(d, "k.keyword") + "," + keywordLinkMemberFields + " FROM " + members +
		" JOIN catalog_keywords k ON k.key=m.key WHERE k.keyword<>'');"
}

func keywordLinksDeleteFromKeywords(d store.Dialect, source string) string {
	fold := keywordFold(d, "k.keyword")
	return "DELETE FROM network_index_keyword_links WHERE (" + keywordLinkColumns + ") IN (SELECT " + fold + "," +
		keywordLinkMemberFields + " FROM " + source + " JOIN network_index_members m ON m.key=k.key WHERE k.keyword<>''" +
		" AND NOT EXISTS (SELECT 1 FROM catalog_keywords other WHERE other.key=k.key AND " +
		keywordFold(d, "other.keyword") + "=" + fold + "));"
}

func sqliteKeywordLinkTriggers() string {
	const now = "NOT " + freshSQLiteProjection + " AND NOT EXISTS (SELECT 1 FROM network_index_keyword_bulk)"
	const newKeyword = "(SELECT NEW.key AS key,NEW.keyword AS keyword) k"
	const oldKeyword = "(SELECT OLD.key AS key,OLD.keyword AS keyword) k"
	const newMember = "(SELECT NEW.key AS key,NEW.scope AS scope,NEW.studio AS studio,NEW.eligible AS eligible,NEW.rating_rank AS rating_rank,NEW.released_ts AS released_ts) m"
	const oldMember = "(SELECT OLD.key AS key,OLD.scope AS scope,OLD.studio AS studio,OLD.eligible AS eligible,OLD.rating_rank AS rating_rank,OLD.released_ts AS released_ts) m"
	add := keywordLinksFromKeywords(store.SQLite, newKeyword) + sqliteBumpChangedPresence
	remove := keywordLinksDeleteFromKeywords(store.SQLite, oldKeyword) + sqliteBumpChangedPresence
	addMember := keywordLinksFromMembers(store.SQLite, newMember) + sqliteBumpChangedPresence
	removeMember := keywordLinksDeleteFromMembers(store.SQLite, oldMember) + sqliteBumpChangedPresence
	return "CREATE TRIGGER IF NOT EXISTS network_keyword_links_insert AFTER INSERT ON catalog_keywords" +
		" WHEN NEW.keyword<>'' AND " + now + " AND EXISTS (SELECT 1 FROM network_index_members WHERE key=NEW.key)" +
		" BEGIN " + add + " END;" +
		"CREATE TRIGGER IF NOT EXISTS network_keyword_links_queue AFTER INSERT ON catalog_keywords" +
		" WHEN NEW.keyword<>'' AND EXISTS (SELECT 1 FROM network_index_keyword_bulk)" +
		" AND NOT EXISTS (SELECT 1 FROM network_index_keyword_pending WHERE key=NEW.key)" +
		" AND EXISTS (SELECT 1 FROM network_index_members WHERE key=NEW.key)" +
		" BEGIN INSERT OR IGNORE INTO network_index_keyword_pending VALUES(NEW.key); END;" +
		"CREATE TRIGGER IF NOT EXISTS network_keyword_links_delete AFTER DELETE ON catalog_keywords" +
		" WHEN NOT " + freshSQLiteProjection + " AND OLD.keyword<>'' AND EXISTS (SELECT 1 FROM network_index_members WHERE key=OLD.key)" +
		" BEGIN " + remove + " END;" +
		"CREATE TRIGGER IF NOT EXISTS network_keyword_links_update AFTER UPDATE OF key,keyword ON catalog_keywords" +
		" WHEN NOT " + freshSQLiteProjection + " AND (OLD.key IS NOT NEW.key OR OLD.keyword IS NOT NEW.keyword) BEGIN " + remove + add + " END;" +
		"CREATE TRIGGER IF NOT EXISTS network_keyword_links_member_insert AFTER INSERT ON network_index_members WHEN NOT " + membershipBatchActive + " BEGIN " + addMember + " END;" +
		"CREATE TRIGGER IF NOT EXISTS network_keyword_links_member_delete AFTER DELETE ON network_index_members WHEN NOT " + membershipBatchActive + " BEGIN " + removeMember + " END;" +
		"CREATE TRIGGER IF NOT EXISTS network_keyword_links_member_queue_add AFTER INSERT ON network_index_members WHEN " +
		membershipBatchActive + " AND NOT " + freshSQLiteProjection + " BEGIN " + queueMembershipKeywords("NEW", "1") + " END;" +
		"CREATE TRIGGER IF NOT EXISTS network_keyword_links_member_queue_remove AFTER DELETE ON network_index_members WHEN " +
		membershipBatchActive + " AND NOT " + freshSQLiteProjection + " BEGIN " + queueMembershipKeywords("OLD", "0") + " END;" +
		"CREATE TRIGGER IF NOT EXISTS network_keyword_links_member_release AFTER UPDATE OF released_ts ON network_index_members" +
		" WHEN NOT " + freshSQLiteProjection + " AND OLD.released_ts IS NOT NEW.released_ts BEGIN " + removeMember + addMember + " END;"
}

func postgresKeywordLinkTriggers() string {
	statement := func(name, event, table, transition, body string) string {
		return postgresTriggerFunction(name, body) + "CREATE OR REPLACE TRIGGER " + name + " AFTER " + event + " ON " + table +
			" REFERENCING " + transition + " FOR EACH STATEMENT EXECUTE FUNCTION " + name + "();"
	}
	const keywordNew = "changed k"
	const lockNewKeys = "PERFORM 1 FROM catalog_titles WHERE type='show' AND key IN (SELECT key FROM changed) ORDER BY key FOR NO KEY UPDATE;"
	const lockUpdatedKeys = "PERFORM 1 FROM catalog_titles WHERE type='show' AND key IN (SELECT key FROM old_rows UNION SELECT key FROM new_rows) ORDER BY key FOR NO KEY UPDATE;"
	const oldRelease = "(SELECT o.* FROM old_rows o JOIN new_rows n USING(key,scope,studio) WHERE o.released_ts<>n.released_ts) m"
	const newRelease = "(SELECT n.* FROM old_rows o JOIN new_rows n USING(key,scope,studio) WHERE o.released_ts<>n.released_ts) m"
	return statement("network_keyword_links_insert", "INSERT", "catalog_keywords", "NEW TABLE AS changed",
		postgresSkipFresh+lockNewKeys+keywordLinksFromKeywords(store.Postgres, keywordNew)+pgBumpChangedPresence) +
		statement("network_keyword_links_delete", "DELETE", "catalog_keywords", "OLD TABLE AS changed",
			postgresSkipFresh+lockNewKeys+keywordLinksDeleteFromKeywords(store.Postgres, keywordNew)+pgBumpChangedPresence) +
		statement("network_keyword_links_update", "UPDATE", "catalog_keywords", "OLD TABLE AS old_rows NEW TABLE AS new_rows",
			// A shadow-only or unchanged row should not write links.
			postgresSkipFresh+"IF EXISTS (SELECT key,keyword FROM old_rows EXCEPT SELECT key,keyword FROM new_rows) OR "+
				"EXISTS (SELECT key,keyword FROM new_rows EXCEPT SELECT key,keyword FROM old_rows) THEN "+
				lockUpdatedKeys+keywordLinksDeleteFromKeywords(store.Postgres, "old_rows k")+pgBumpChangedPresence+keywordLinksFromKeywords(store.Postgres, "new_rows k")+pgBumpChangedPresence+" END IF;") +
		statement("network_keyword_links_member_insert", "INSERT", "network_index_members", "NEW TABLE AS changed",
			postgresSkipFresh+keywordLinksFromMembers(store.Postgres, "changed m")+pgBumpChangedPresence) +
		statement("network_keyword_links_member_delete", "DELETE", "network_index_members", "OLD TABLE AS changed",
			postgresSkipFresh+keywordLinksDeleteFromMembers(store.Postgres, "changed m")+pgBumpChangedPresence) +
		statement("network_keyword_links_member_release", "UPDATE", "network_index_members", "OLD TABLE AS old_rows NEW TABLE AS new_rows",
			postgresSkipFresh+"IF EXISTS (SELECT 1 FROM "+oldRelease+") THEN "+
				keywordLinksDeleteFromMembers(store.Postgres, oldRelease)+pgBumpChangedPresence+keywordLinksFromMembers(store.Postgres, newRelease)+pgBumpChangedPresence+" END IF;")
}

// Sort the compact links in primary-key order once per SQLite bulk INSERT.
// An INSERT through stock SQLite still maintains each association immediately.
func flushSQLiteKeywordLinks() string {
	return insertKeywordLinks + "SELECT " + keywordFold(store.SQLite, "k.keyword") + "," + keywordLinkMemberFields +
		" FROM network_index_keyword_pending w CROSS JOIN network_index_members m" +
		" JOIN catalog_keywords k ON k.key=w.key WHERE m.key=w.key AND k.keyword<>''" +
		" ORDER BY 1,2,3,4,5,6,7" + keywordLinkConflict + sqliteBumpChangedPresence +
		"DELETE FROM network_index_keyword_pending;DELETE FROM network_index_keyword_bulk;"
}

func init() {
	store.RegisterLocalTable("network_index_keyword_links")
	store.RegisterLocalTable("network_index_keyword_bulk")
	store.RegisterLocalTable("network_index_keyword_pending")
	store.RegisterSQLiteInsertBatch(store.SQLiteInsertBatch{Table: "catalog_keywords", Marker: "network_index_keyword_bulk", Flush: flushSQLiteKeywordLinks()})
	store.RegisterRestore("network_index_zzzx_keyword_links", func(context.Context, *sql.Tx) (func(context.Context, *sql.Tx) error, error) {
		return func(ctx context.Context, tx *sql.Tx) error {
			d := store.RestoreDialect(ctx)
			steps := []string{"DELETE FROM network_index_keyword_links", keywordLinksFromMembers(d, "network_index_members m")}
			return restoreRuleProjections(ctx, tx, []string{"network_index_keyword_links"}, steps)
		}, nil
	}, "network_index_keyword_links")
}

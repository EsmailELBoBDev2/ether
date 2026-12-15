package networkindex

import (
	"strings"

	"github.com/braedonsaunders/ether/internal/store"
)

func init() {
	store.Register("network_index", 2, "SELECT 1;")
	store.RegisterDialect("network_index", 2, store.Postgres, postgresIncremental())
}

func postgresIncremental() string {
	const keyLookup = "PERFORM 1 FROM catalog_titles WHERE key="
	const memberValues = "t.content_rating_rank,CASE WHEN t.browsable=1 AND t.released_ts<>0 THEN 1 ELSE 0 END,t.released_ts,t.popularity,t.key"
	const base = " FROM catalog_titles t JOIN catalog_studios s ON s.key=t.key"
	const allowed = " AND t.type='show' AND t.adult=0 AND s.studio<>''"
	const upsert = " ON CONFLICT(key,scope,studio) DO NOTHING;"
	scopeRows := "SELECT 'global' AS scope UNION ALL SELECT CASE WHEN t.manual_type='' THEN 'nonmanual' ELSE 'manual-all' END" +
		" UNION ALL SELECT 'manual:'||CAST(t.manual_library AS TEXT) WHERE t.manual_library>0" +
		" UNION ALL SELECT l.scope FROM network_index_links l WHERE l.key=t.key"
	insertStudio := projection + "SELECT d.scope,LOWER(NEW.studio)," + memberValues +
		" FROM catalog_titles t CROSS JOIN LATERAL (" + scopeRows + ") d" +
		" WHERE t.key=NEW.key AND t.type='show' AND t.adult=0 AND NEW.studio<>''" + upsert
	removeStudio := "DELETE FROM network_index_members m WHERE m.key=OLD.key AND m.studio=LOWER(OLD.studio)" +
		" AND NOT EXISTS (SELECT 1 FROM catalog_studios s WHERE s.key=OLD.key AND LOWER(s.studio)=m.studio);"
	insertLink := projection + "SELECT DISTINCT NEW.scope,LOWER(s.studio)," + memberValues +
		base + " WHERE t.key=NEW.key" + allowed + upsert
	removeLink := "DELETE FROM network_index_members WHERE key=OLD.key AND scope=OLD.scope;"
	replace := func(table, columns, remove, insert string) string {
		trigger := "a_network_" + table
		function := "network_delta_" + table
		var changed []string
		for _, col := range strings.Split(columns, ",") {
			changed = append(changed, "OLD."+col+" IS DISTINCT FROM NEW."+col)
		}
		return "DROP TRIGGER " + trigger + " ON " + table + "; DROP TRIGGER " + trigger + "_update ON " + table + ";" +
			"CREATE FUNCTION " + function + "() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN " +
			"IF TG_OP<>'INSERT' THEN " + keyLookup + "OLD.key FOR NO KEY UPDATE; " + remove + " END IF;" +
			"IF TG_OP<>'DELETE' THEN " + keyLookup + "NEW.key FOR NO KEY UPDATE; " + insert + " END IF;" +
			"RETURN NULL; END $$;" +
			"CREATE TRIGGER " + trigger + " AFTER INSERT OR DELETE ON " + table + " FOR EACH ROW EXECUTE FUNCTION " + function + "();" +
			"CREATE TRIGGER " + trigger + "_update AFTER UPDATE OF " + columns + " ON " + table +
			" FOR EACH ROW WHEN (" + strings.Join(changed, " OR ") + ") EXECUTE FUNCTION " + function + "();"
	}
	// Accumulate each statement's changes by bucket. A bulk delete, and an
	// INSERT selecting every scope of a studio, each touch a bucket once.
	const dimensions = "scope,studio,eligible,rating_rank"
	countTrigger := func(event, transition, delta, cleanup string) string {
		name := "network_count_" + event
		return "CREATE FUNCTION " + name + "() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN " +
			"INSERT INTO network_index_counts(" + dimensions + ",titles) SELECT " + dimensions + "," + delta +
			" FROM changed GROUP BY " + dimensions + " ORDER BY " + dimensions +
			" ON CONFLICT(" + dimensions + ") DO UPDATE SET titles=network_index_counts.titles+excluded.titles;" +
			cleanup + " RETURN NULL; END $$;" +
			"CREATE TRIGGER " + name + " AFTER " + event + " ON network_index_members REFERENCING " +
			transition + " TABLE AS changed FOR EACH STATEMENT EXECUTE FUNCTION " + name + "();"
	}
	return "LOCK TABLE catalog_titles,catalog_studios,network_index_links,network_index_members IN SHARE ROW EXCLUSIVE MODE;" +
		"DROP TRIGGER network_count_change ON network_index_members;" +
		countTrigger("insert", "new", "COUNT(*)", "") +
		countTrigger("delete", "old", "-COUNT(*)", "DELETE FROM network_index_counts n USING (SELECT DISTINCT "+dimensions+
			" FROM changed) d WHERE n.scope=d.scope AND n.studio=d.studio AND n.eligible=d.eligible AND n.rating_rank=d.rating_rank AND n.titles=0;") +
		replace("catalog_studios", "key,studio", removeStudio, insertStudio) +
		replace("network_index_links", "key,scope", removeLink, insertLink) +
		"DROP TRIGGER network_rank_update ON catalog_titles;" +
		"CREATE TRIGGER network_rank_update AFTER UPDATE OF popularity ON catalog_titles FOR EACH ROW" +
		" WHEN (NEW.type='show' AND OLD.popularity IS DISTINCT FROM NEW.popularity) EXECUTE FUNCTION network_rank_update();" +
		"CREATE OR REPLACE FUNCTION network_refresh_key(target BIGINT) RETURNS void LANGUAGE plpgsql AS $$ BEGIN " +
		keyLookup + "target FOR NO KEY UPDATE;" +
		"DELETE FROM network_index_members WHERE key=target;" +
		"IF EXISTS(SELECT 1 FROM catalog_studios WHERE key=target AND studio<>'' LIMIT 1) THEN " +
		projection + memberRows("LOWER", "target") + "; END IF; END $$;" +
		"DROP TRIGGER a_network_catalog_titles ON catalog_titles;" +
		"CREATE TRIGGER a_network_catalog_titles_insert AFTER INSERT ON catalog_titles FOR EACH ROW WHEN (NEW.type='show')" +
		" EXECUTE FUNCTION network_refresh_trigger();" +
		"CREATE TRIGGER a_network_catalog_titles_delete AFTER DELETE ON catalog_titles FOR EACH ROW WHEN (OLD.type='show')" +
		" EXECUTE FUNCTION network_refresh_trigger();" +
		"DROP TRIGGER a_network_catalog_titles_update ON catalog_titles;" +
		"CREATE FUNCTION network_refresh_changed_show() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN " +
		"IF OLD.key=NEW.key AND OLD.type=NEW.type AND OLD.adult=NEW.adult AND OLD.browsable=NEW.browsable " +
		"AND OLD.content_rating_rank=NEW.content_rating_rank AND OLD.manual_type=NEW.manual_type AND OLD.manual_library=NEW.manual_library " +
		"AND (OLD.released_ts<>0)=(NEW.released_ts<>0) THEN " +
		"UPDATE network_index_members SET released_ts=NEW.released_ts WHERE key=NEW.key; " +
		"ELSE IF OLD.key<>NEW.key AND OLD.type='show' THEN PERFORM network_refresh_key(OLD.key); END IF;" +
		"PERFORM network_refresh_key(NEW.key); END IF; RETURN NULL; END $$;" +
		"CREATE TRIGGER a_network_catalog_titles_update AFTER UPDATE OF " + titleColumns + " ON catalog_titles FOR EACH ROW WHEN (" +
		" (OLD.type='show' OR NEW.type='show') AND (OLD.key IS DISTINCT FROM NEW.key OR OLD.type IS DISTINCT FROM NEW.type OR " +
		"OLD.adult IS DISTINCT FROM NEW.adult OR OLD.browsable IS DISTINCT FROM NEW.browsable OR OLD.released_ts IS DISTINCT FROM NEW.released_ts OR " +
		"OLD.content_rating_rank IS DISTINCT FROM NEW.content_rating_rank OR OLD.manual_type IS DISTINCT FROM NEW.manual_type OR " +
		"OLD.manual_library IS DISTINCT FROM NEW.manual_library)) EXECUTE FUNCTION network_refresh_changed_show();"
}

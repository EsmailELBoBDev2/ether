package networkindex

import (
	"context"
	"database/sql"
	"strings"

	"github.com/braedonsaunders/ether/internal/store"
)

const memberData = "t.content_rating_rank,CASE WHEN t.browsable=1 AND t.released_ts<>0 THEN 1 ELSE 0 END,t.released_ts,t.popularity,t.key"
const studioJoin = " FROM catalog_titles t JOIN catalog_studios s ON s.key=t.key"
const networkTitle = "t.type='show' AND t.adult=0"
const memberIgnore = " ON CONFLICT(key,scope,studio) DO NOTHING;"

// The complete catalogue is the union of nonmanual and manual-all. Keeping
// one copy of a title in that partition also removes its duplicate facet rows.
func compactMemberRows(fold, key, studio string) string {
	from := studioJoin
	if studio == "" {
		studio = "s.studio"
	} else {
		from = " FROM catalog_titles t"
	}
	where := " WHERE " + networkTitle + " AND " + studio + "<>''"
	if key != "" {
		where += " AND t.key=" + key
	}
	fields := "," + fold + "(" + studio + ")," + memberData
	return "SELECT CASE WHEN t.manual_type='' THEN 'nonmanual' ELSE 'manual-all' END" + fields + from + where +
		" UNION SELECT 'manual:'||CAST(t.manual_library AS TEXT)" + fields + from + where + " AND t.manual_library>0" +
		" UNION SELECT l.scope" + fields + from + " JOIN network_index_links l ON l.key=t.key" + where
}

func compactAddLink(fold string) string {
	return projection + "SELECT DISTINCT NEW.scope," + fold + "(s.studio)," + memberData +
		studioJoin + " WHERE t.key=NEW.key AND " + networkTitle + " AND s.studio<>''" + memberIgnore
}

func compactRemoveStudio(fold string) string {
	return "DELETE FROM network_index_members WHERE key=OLD.key AND studio=" + fold + "(OLD.studio)" +
		" AND NOT EXISTS (SELECT 1 FROM catalog_studios s WHERE s.key=OLD.key AND " + fold + "(s.studio)=" + fold + "(OLD.studio));"
}

const removeLink = "DELETE FROM network_index_members WHERE key=OLD.key AND scope=OLD.scope;"

func init() {
	const compact = "DELETE FROM network_index_members WHERE scope='global'; DROP INDEX network_index_policy;"
	store.Register("network_index", 4, compact+sqliteCompactDeltas())
	store.RegisterDialect("network_index", 4, store.Postgres,
		"LOCK TABLE catalog_titles,catalog_studios,network_index_links,network_index_members IN SHARE ROW EXCLUSIVE MODE;"+
			compact+postgresCompactDeltas())
}

func sqliteCompactDeltas() string {
	const fold = "LOWER"
	var out strings.Builder
	for _, change := range []struct {
		table, watched, changed, add, remove string
	}{
		{"catalog_studios", "key,studio", "OLD.key IS NOT NEW.key OR OLD.studio IS NOT NEW.studio",
			projection + compactMemberRows(fold, "NEW.key", "NEW.studio") + memberIgnore, compactRemoveStudio(fold)},
		{"network_index_links", "key,scope", "OLD.key IS NOT NEW.key OR OLD.scope IS NOT NEW.scope", compactAddLink(fold), removeLink},
	} {
		prefix := "a_network_" + change.table
		out.WriteString("DROP TRIGGER " + prefix + "_insert; DROP TRIGGER " + prefix + "_delete; DROP TRIGGER " + prefix + "_update;")
		out.WriteString("CREATE TRIGGER " + prefix + "_insert AFTER INSERT ON " + change.table + " BEGIN " + change.add + " END;")
		out.WriteString("CREATE TRIGGER " + prefix + "_delete AFTER DELETE ON " + change.table + " BEGIN " + change.remove + " END;")
		out.WriteString("CREATE TRIGGER " + prefix + "_update AFTER UPDATE OF " + change.watched + " ON " + change.table +
			" WHEN " + change.changed + " BEGIN " + change.remove + change.add + " END;")
	}
	const titleChanged = "OLD.key IS NOT NEW.key OR OLD.type IS NOT NEW.type OR OLD.adult IS NOT NEW.adult OR " +
		"OLD.browsable IS NOT NEW.browsable OR OLD.content_rating_rank IS NOT NEW.content_rating_rank OR " +
		"OLD.manual_type IS NOT NEW.manual_type OR OLD.manual_library IS NOT NEW.manual_library OR " +
		"(OLD.released_ts<>0) IS NOT (NEW.released_ts<>0)"
	add := projection + compactMemberRows(fold, "NEW.key", "") + ";"
	const remove = "DELETE FROM network_index_members WHERE key=OLD.key;"
	out.WriteString("DROP TRIGGER a_network_catalog_titles_insert; DROP TRIGGER a_network_catalog_titles_delete; DROP TRIGGER a_network_catalog_titles_update;")
	out.WriteString("DROP TRIGGER network_rank_update;")
	out.WriteString("CREATE TRIGGER a_network_catalog_titles_insert AFTER INSERT ON catalog_titles WHEN NEW.type='show' AND" +
		" EXISTS (SELECT 1 FROM catalog_studios WHERE key=NEW.key LIMIT 1) BEGIN " + add + " END;")
	out.WriteString("CREATE TRIGGER a_network_catalog_titles_delete AFTER DELETE ON catalog_titles WHEN OLD.type='show' BEGIN " + remove + " END;")
	out.WriteString("CREATE TRIGGER a_network_catalog_titles_update AFTER UPDATE OF " + titleColumns + " ON catalog_titles WHEN " +
		"(OLD.type='show' OR NEW.type='show') AND (" + titleChanged + ") BEGIN " + remove + add + " END;")
	out.WriteString("CREATE TRIGGER network_member_dates_rank AFTER UPDATE OF released_ts,popularity ON catalog_titles WHEN NEW.type='show' AND NOT (" +
		titleChanged + ") AND (OLD.released_ts IS NOT NEW.released_ts OR OLD.popularity IS NOT NEW.popularity)" +
		" BEGIN UPDATE network_index_members SET released_ts=NEW.released_ts,popularity=NEW.popularity WHERE key=NEW.key; END;")
	return out.String()
}

func postgresCompactDeltas() string {
	const fold = "LOWER"
	const lock = "PERFORM 1 FROM catalog_titles WHERE key="
	replace := func(table, add, remove string) string {
		return "CREATE OR REPLACE FUNCTION network_delta_" + table + "() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN " +
			"IF TG_OP<>'INSERT' THEN " + lock + "OLD.key FOR NO KEY UPDATE; " + remove + " END IF;" +
			"IF TG_OP<>'DELETE' THEN " + lock + "NEW.key FOR NO KEY UPDATE; " + add + " END IF;" +
			"RETURN NULL; END $$;"
	}
	return replace("catalog_studios", projection+compactMemberRows(fold, "NEW.key", "NEW.studio")+memberIgnore, compactRemoveStudio(fold)) +
		replace("network_index_links", compactAddLink(fold), removeLink) +
		"CREATE OR REPLACE FUNCTION network_refresh_key(target BIGINT) RETURNS void LANGUAGE plpgsql AS $$ BEGIN " +
		lock + "target FOR NO KEY UPDATE;" +
		"DELETE FROM network_index_members WHERE key=target;" +
		"IF EXISTS(SELECT 1 FROM catalog_studios WHERE key=target AND studio<>'' LIMIT 1) THEN " +
		projection + compactMemberRows(fold, "target", "") + "; END IF; END $$;"
}

func init() {
	// Earlier queue builds used a connection-local Unicode function in their
	// SQLite triggers. Replace those triggers before rebuilding the stored
	// SQLite keys with built-in LOWER so stock SQLite can write the tables.
	var drop strings.Builder
	for _, trigger := range []string{
		"network_facet_member_add", "network_facet_member_remove", "a_network_facet_genre_add",
		"a_network_facet_genre_remove", "a_network_facet_genre_update", "network_facet_year",
	} {
		drop.WriteString("DROP TRIGGER " + trigger + ";")
	}
	store.Register("network_index", 5, "SELECT 1;")
	store.RegisterSQLiteApply("network_index", 5, func(ctx context.Context, tx *sql.Tx) error {
		var legacy bool
		if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE type='trigger'"+
			" AND name='network_facet_member_add' AND instr(LOWER(sql),'unicode_lower')>0)").Scan(&legacy); err != nil || !legacy {
			return err
		}
		_, err := tx.ExecContext(ctx, sqliteCompactDeltas()+drop.String()+sqliteFacetTriggers()+
			"DELETE FROM network_index_members;"+projection+compactMemberRows("LOWER", "", "")+";")
		return err
	})
	store.RegisterDialect("network_index", 5, store.Postgres, "SELECT 1;")
}

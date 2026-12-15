// Package networkindex maintains the local network and library membership index.
package networkindex

import (
	"context"
	"database/sql"
	"strings"

	"github.com/braedonsaunders/ether/internal/store"
)

const schema = `
CREATE TABLE network_index_links (
 key BIGINT NOT NULL, scope TEXT NOT NULL, PRIMARY KEY(key,scope)
);
CREATE TABLE network_index_members (
 scope TEXT NOT NULL, studio TEXT NOT NULL, rating_rank BIGINT NOT NULL,
 eligible BIGINT NOT NULL, released_ts BIGINT NOT NULL, popularity DOUBLE PRECISION NOT NULL,
 key BIGINT NOT NULL, PRIMARY KEY(key,scope,studio)
);
CREATE INDEX network_index_release ON network_index_members(scope,studio,eligible,rating_rank,released_ts,key);
CREATE INDEX network_index_policy ON network_index_members(scope,studio,rating_rank,eligible,released_ts,key);
CREATE INDEX network_index_rank ON network_index_members(scope,studio,eligible,rating_rank,popularity DESC,released_ts DESC,key);
CREATE TABLE network_index_counts (
 scope TEXT NOT NULL, studio TEXT NOT NULL, eligible BIGINT NOT NULL,
 rating_rank BIGINT NOT NULL, titles BIGINT NOT NULL, PRIMARY KEY(scope,studio,eligible,rating_rank)
);`

const projection = `INSERT INTO network_index_members(scope,studio,rating_rank,eligible,released_ts,popularity,key) `

// memberRows supplies each populated scope once. Owned libraries can admit
// local shows regardless of the general catalogue's browse and release flags.
func memberRows(fold, key string) string {
	base := " FROM catalog_titles t JOIN catalog_studios s ON s.key=t.key"
	where := " WHERE t.type='show' AND t.adult=0 AND s.studio<>''"
	if key != "" {
		where += " AND t.key=" + key
	}
	tail := "," + fold + "(s.studio),t.content_rating_rank,CASE WHEN t.browsable=1 AND t.released_ts<>0 THEN 1 ELSE 0 END,t.released_ts,t.popularity,t.key"
	return "SELECT 'global'" + tail + base + where +
		" UNION SELECT CASE WHEN t.manual_type='' THEN 'nonmanual' ELSE 'manual-all' END" + tail + base + where +
		" UNION SELECT 'manual:'||CAST(t.manual_library AS TEXT)" + tail + base + where + " AND t.manual_library>0" +
		" UNION SELECT l.scope" + tail + base + " JOIN network_index_links l ON l.key=t.key" + where
}

const titleColumns = "key,type,adult,browsable,released_ts,content_rating_rank,manual_type,manual_library"

func init() {
	const component = "network_index"
	store.RegisterAfter(component, "catalog")
	countChange := func(row, delta string) string {
		return "INSERT INTO network_index_counts(scope,studio,eligible,rating_rank,titles) VALUES (" +
			row + ".scope," + row + ".studio," + row + ".eligible," + row + ".rating_rank," + delta + ")" +
			" ON CONFLICT(scope,studio,eligible,rating_rank) DO UPDATE SET titles=network_index_counts.titles+excluded.titles;"
	}
	cleanCount := "DELETE FROM network_index_counts WHERE scope=OLD.scope AND studio=OLD.studio AND eligible=OLD.eligible AND rating_rank=OLD.rating_rank AND titles=0;"
	deleteKey := func(key string) string { return "DELETE FROM network_index_members WHERE key=" + key + ";" }
	refresh := func(fold, key string) string { return deleteKey(key) + projection + memberRows(fold, key) + ";" }
	var sqlite strings.Builder
	sqlite.WriteString(schema + projection + memberRows("unicode_lower", "") + ";")
	sqlite.WriteString("INSERT INTO network_index_counts SELECT scope,studio,eligible,rating_rank,COUNT(*) FROM network_index_members GROUP BY scope,studio,eligible,rating_rank;")
	sqlite.WriteString("CREATE TRIGGER network_count_insert AFTER INSERT ON network_index_members BEGIN " + countChange("NEW", "1") + " END;")
	sqlite.WriteString("CREATE TRIGGER network_count_delete AFTER DELETE ON network_index_members BEGIN " + countChange("OLD", "-1") + cleanCount + " END;")
	sqlite.WriteString("CREATE TRIGGER network_rank_update AFTER UPDATE OF popularity ON catalog_titles WHEN OLD.popularity IS NOT NEW.popularity" +
		" BEGIN UPDATE network_index_members SET popularity=NEW.popularity WHERE key=NEW.key; END;")
	for _, t := range []struct{ table, cols string }{
		{"catalog_titles", titleColumns}, {"catalog_studios", "key,studio"}, {"network_index_links", "key,scope"},
	} {
		prefix := "CREATE TRIGGER a_network_" + t.table
		sqlite.WriteString(prefix + "_insert AFTER INSERT ON " + t.table + " BEGIN " + refresh("unicode_lower", "NEW.key") + " END;")
		sqlite.WriteString(prefix + "_delete AFTER DELETE ON " + t.table + " BEGIN " + refresh("unicode_lower", "OLD.key") + " END;")
		var changes []string
		for _, col := range strings.Split(t.cols, ",") {
			changes = append(changes, "OLD."+col+" IS NOT NEW."+col)
		}
		sqlite.WriteString(prefix + "_update AFTER UPDATE OF " + t.cols + " ON " + t.table +
			" WHEN " + strings.Join(changes, " OR ") + " BEGIN " + deleteKey("OLD.key") + refresh("unicode_lower", "NEW.key") + " END;")
	}
	store.Register(component, 1, sqlite.String())

	pg := "LOCK TABLE catalog_titles,catalog_studios IN SHARE ROW EXCLUSIVE MODE;" + schema +
		projection + memberRows("LOWER", "") + ";" +
		"INSERT INTO network_index_counts SELECT scope,studio,eligible,rating_rank,COUNT(*) FROM network_index_members GROUP BY scope,studio,eligible,rating_rank;" +
		"CREATE FUNCTION network_count_change() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN IF TG_OP='INSERT' THEN " +
		countChange("NEW", "1") + " ELSE " + countChange("OLD", "-1") + cleanCount + " END IF; RETURN NULL; END $$;" +
		"CREATE TRIGGER network_count_change AFTER INSERT OR DELETE ON network_index_members FOR EACH ROW EXECUTE FUNCTION network_count_change();" +
		"CREATE FUNCTION network_rank_update() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN UPDATE network_index_members" +
		" SET popularity=NEW.popularity WHERE key=NEW.key; RETURN NULL; END $$;" +
		"CREATE TRIGGER network_rank_update AFTER UPDATE OF popularity ON catalog_titles FOR EACH ROW" +
		" WHEN (OLD.popularity IS DISTINCT FROM NEW.popularity) EXECUTE FUNCTION network_rank_update();" +
		"CREATE FUNCTION network_refresh_key(target BIGINT) RETURNS void LANGUAGE plpgsql AS $$ BEGIN " +
		" PERFORM 1 FROM catalog_titles WHERE key=target FOR NO KEY UPDATE;" + refresh("LOWER", "target") + " END $$;" +
		"CREATE FUNCTION network_refresh_trigger() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN " +
		"IF TG_OP='DELETE' THEN PERFORM network_refresh_key(OLD.key); ELSE " +
		"IF TG_OP='UPDATE' AND OLD.key<>NEW.key THEN PERFORM network_refresh_key(OLD.key); END IF;" +
		"PERFORM network_refresh_key(NEW.key); END IF; RETURN NULL; END $$;"
	for _, t := range []struct{ table, cols string }{
		{"catalog_titles", titleColumns}, {"catalog_studios", "key,studio"}, {"network_index_links", "key,scope"},
	} {
		prefix := "CREATE TRIGGER a_network_" + t.table
		pg += prefix + " AFTER INSERT OR DELETE ON " + t.table + " FOR EACH ROW EXECUTE FUNCTION network_refresh_trigger();"
		var changes []string
		for _, col := range strings.Split(t.cols, ",") {
			changes = append(changes, "OLD."+col+" IS DISTINCT FROM NEW."+col)
		}
		pg += prefix + "_update AFTER UPDATE OF " + t.cols + " ON " + t.table + " FOR EACH ROW WHEN (" +
			strings.Join(changes, " OR ") + ") EXECUTE FUNCTION network_refresh_trigger();"
	}
	store.RegisterDialect(component, 1, store.Postgres, pg)

	store.RegisterLocalTable("network_index_links")
	store.RegisterLocalTable("network_index_members")
	store.RegisterLocalTable("network_index_counts")
	store.RegisterRestore("network_index_zz_counts", func(context.Context, *sql.Tx) (func(context.Context, *sql.Tx) error, error) {
		return func(ctx context.Context, tx *sql.Tx) error {
			if store.RestoreDialect(ctx) == store.Postgres {
				return store.RebuildPostgresRestoreTables(ctx, tx, []string{"network_index_members", "network_index_counts"},
					"TRUNCATE network_index_members,network_index_counts", projection+compactMemberRows("LOWER", "", ""),
					"INSERT INTO network_index_counts SELECT scope,studio,eligible,rating_rank,COUNT(*) FROM network_index_members GROUP BY scope,studio,eligible,rating_rank")
			}
			if _, err := tx.ExecContext(ctx, "DELETE FROM network_index_members"); err != nil {
				return err
			}
			_, err := tx.ExecContext(ctx, projection+compactMemberRows("unicode_lower", "", ""))
			return err
		}, nil
	}, "network_index_members", "network_index_counts")
}

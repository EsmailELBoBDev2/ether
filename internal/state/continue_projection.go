package state

import (
	"fmt"
	"strings"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
)

func init() {
	const component = "state_continue_projection"
	store.RegisterAfter(component, "state", "catalog_identity_ancestry")
	var sqlite, postgres strings.Builder
	for _, src := range []struct {
		table, name, id, stamp, eligible string
	}{
		{"state_history", "history", "id", "viewed_at", "completed=1"},
		{"state_watch", "watch", "rating_key", "last_viewed_at", "view_count>0"},
	} {
		build := func(pg bool) string {
			var out strings.Builder
			candidates := "state_continue_" + src.name + "_candidates"
			leaders := "state_continue_" + src.name + "_leaders"
			columns := "(user_id,source_id,rating_key,series,stamp)"
			fmt.Fprintf(&out, `CREATE TABLE %s (
 user_id BIGINT NOT NULL, source_id BIGINT NOT NULL, rating_key BIGINT NOT NULL,
 series BIGINT NOT NULL, stamp BIGINT NOT NULL, PRIMARY KEY(user_id,source_id));
CREATE INDEX %s_series ON %s(user_id,series,stamp DESC,source_id DESC);
CREATE TABLE %s (
 user_id BIGINT NOT NULL, source_id BIGINT NOT NULL, rating_key BIGINT NOT NULL,
 series BIGINT NOT NULL, stamp BIGINT NOT NULL, PRIMARY KEY(user_id,series));
CREATE INDEX %s_recency ON %s(user_id,stamp DESC,source_id DESC);
`, candidates, candidates, candidates, leaders, leaders, leaders)
			projection := func(alias, from string) string {
				key := alias + ".rating_key"
				allocated := "(SELECT NULLIF(a.show_key,0) FROM catalog_allocated_child a WHERE a.key=" + key + ")"
				snapshot := ""
				if src.name == "history" {
					extract := "CAST(json_extract(" + alias + ".snapshot,'$.showKey') AS BIGINT)"
					if pg {
						extract = "CAST(CAST(NULLIF(" + alias + ".snapshot,'') AS JSON)->>'showKey' AS BIGINT)"
					} else {
						extract = "CASE WHEN json_valid(" + alias + ".snapshot) THEN " + extract + " END"
					}
					snapshot = ",NULLIF(" + extract + ",0)"
				}
				return "SELECT " + alias + ".user_id," + alias + "." + src.id + "," + key +
					",COALESCE(" + store.CatalogShowKeySQL(key, allocated) + snapshot + "," + key + ")," + alias + "." + src.stamp +
					from + " WHERE " + alias + "." + src.eligible + " AND " + store.RatingKeyKindSQL(key) + "=" + fmt.Sprint(core.KindEpisode)
			}
			fmt.Fprintf(&out, "INSERT INTO %s%s %s;\n", candidates, columns, projection("s", " FROM "+src.table+" s"))
			fmt.Fprintf(&out, `INSERT INTO %s%s
 SELECT user_id,source_id,rating_key,series,stamp FROM (
 SELECT c.*,ROW_NUMBER() OVER(PARTITION BY user_id,series ORDER BY stamp DESC,source_id DESC) AS position
 FROM %s c) ranked WHERE position=1;
`, leaders, columns, candidates)
			refresh := func(row string, remove bool) string {
				match := "user_id=" + row + ".user_id AND source_id=" + row + "." + src.id
				group := "user_id=" + row + ".user_id AND series=(SELECT series FROM " + candidates + " WHERE " + match + ")"
				// Keep the dirty group discoverable until its replacement has been selected.
				prefix := ""
				if pg {
					prefix = "PERFORM pg_advisory_xact_lock(hashtextextended('state_continue:' || CAST(" + row + ".user_id AS TEXT),0));\n"
				}
				if remove {
					return prefix + "DELETE FROM " + leaders + " WHERE " + group + " AND source_id=" + row + "." + src.id + ";\n" +
						"INSERT INTO " + leaders + columns + " SELECT user_id,source_id,rating_key,series,stamp FROM " + candidates +
						" WHERE " + group + " AND source_id<>" + row + "." + src.id +
						" ORDER BY stamp DESC,source_id DESC LIMIT 1 ON CONFLICT(user_id,series) DO NOTHING;\n" +
						"DELETE FROM " + candidates + " WHERE " + match + ";\n"
				}
				return prefix + "INSERT INTO " + candidates + columns + " " + projection(row, "") + ";\n" +
					"INSERT INTO " + leaders + columns + " SELECT user_id,source_id,rating_key,series,stamp FROM " + candidates + " WHERE " + match +
					" ON CONFLICT(user_id,series) DO UPDATE SET source_id=excluded.source_id,rating_key=excluded.rating_key,stamp=excluded.stamp" +
					" WHERE excluded.stamp>" + leaders + ".stamp OR (excluded.stamp=" + leaders + ".stamp AND excluded.source_id>" + leaders + ".source_id);\n"
			}
			if pg {
				fmt.Fprintf(&out, `CREATE FUNCTION %s_refresh() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF TG_OP <> 'INSERT' THEN %s END IF;
 IF TG_OP <> 'DELETE' THEN %s END IF;
 RETURN NULL;
END; $$;
CREATE TRIGGER %s_refresh AFTER INSERT OR UPDATE OR DELETE ON %s FOR EACH ROW EXECUTE FUNCTION %s_refresh();
`, leaders, refresh("old", true), refresh("new", false), leaders, src.table, leaders)
			} else {
				for _, operation := range []string{"INSERT", "UPDATE", "DELETE"} {
					fmt.Fprintf(&out, "CREATE TRIGGER %s_%s AFTER %s ON %s BEGIN\n", leaders, strings.ToLower(operation), operation, src.table)
					if operation != "INSERT" {
						out.WriteString(refresh("old", true))
					}
					if operation != "DELETE" {
						out.WriteString(refresh("new", false))
					}
					out.WriteString("END;\n")
				}
			}
			return out.String()
		}
		sqlite.WriteString(build(false))
		postgres.WriteString(build(true))
	}
	store.Register(component, 1, sqlite.String())
	store.RegisterDialect(component, 1, store.Postgres, postgres.String())
}

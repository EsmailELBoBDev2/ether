package networkindex

import (
	"context"
	"database/sql"

	"github.com/braedonsaunders/ether/internal/store"
)

const keywordSchema = `
CREATE TABLE network_index_keywords (keyword TEXT PRIMARY KEY);
CREATE TABLE network_index_keyword_members (
 keyword TEXT NOT NULL, scope TEXT NOT NULL, studio TEXT NOT NULL, eligible BIGINT NOT NULL,
 rating_rank BIGINT NOT NULL, key BIGINT NOT NULL,
 PRIMARY KEY(keyword,scope,studio,eligible,rating_rank,key)
);
CREATE INDEX network_index_keyword_member_key ON network_index_keyword_members(key,scope,studio,keyword);
CREATE TABLE network_index_keyword_counts (
 keyword TEXT NOT NULL, scope TEXT NOT NULL, studio TEXT NOT NULL, eligible BIGINT NOT NULL,
 rating_rank BIGINT NOT NULL, titles BIGINT NOT NULL,
 PRIMARY KEY(keyword,scope,studio,eligible,rating_rank)
);`

const keywordDims = "keyword,scope,studio,eligible,rating_rank"
const insertKeywordMembers = "INSERT INTO network_index_keyword_members(" + keywordDims + ",key) "
const keywordProjection = "SELECT w.keyword,m.scope,m.studio,m.eligible,m.rating_rank,m.key"
const ignoreKeywordMember = " ON CONFLICT(" + keywordDims + ",key) DO NOTHING;"

const backfillKeyword = insertKeywordMembers +
	"SELECT NEW.keyword,m.scope,m.studio,m.eligible,m.rating_rank,m.key FROM catalog_keywords k" +
	" JOIN network_index_members m ON m.key=k.key WHERE LOWER(k.keyword)=NEW.keyword" + ignoreKeywordMember

const clearKeyword = "DELETE FROM network_index_keyword_members WHERE keyword=OLD.keyword;"
const addTitleKeyword = insertKeywordMembers + keywordProjection +
	" FROM network_index_keywords w JOIN network_index_members m ON m.key=NEW.key" +
	" WHERE w.keyword=LOWER(NEW.keyword)" + ignoreKeywordMember
const removeTitleKeyword = "DELETE FROM network_index_keyword_members WHERE key=OLD.key AND keyword=LOWER(OLD.keyword)" +
	" AND NOT EXISTS (SELECT 1 FROM catalog_keywords k WHERE k.key=OLD.key AND LOWER(k.keyword)=LOWER(OLD.keyword));"

func addMemberKeywords(members string) string {
	return insertKeywordMembers + keywordProjection + " FROM " + members +
		" JOIN catalog_keywords k ON k.key=m.key JOIN network_index_keywords w ON w.keyword=LOWER(k.keyword)" + ignoreKeywordMember
}

const clearTitleKeywords = "DELETE FROM network_index_keyword_members WHERE key=OLD.key AND scope=OLD.scope AND studio=OLD.studio;"
const countKeywordUpsert = " ON CONFLICT(" + keywordDims + ") DO UPDATE SET titles=network_index_keyword_counts.titles+excluded.titles;"
const countKeywordDelete = "DELETE FROM network_index_keyword_counts WHERE titles=0"

func sqliteKeywordTriggers() string {
	const newByKey = "NEW.keyword,NEW.scope,NEW.studio,NEW.eligible,NEW.rating_rank"
	const oldByKey = "OLD.keyword,OLD.scope,OLD.studio,OLD.eligible,OLD.rating_rank"
	const countInsert = "INSERT INTO network_index_keyword_counts(" + keywordDims + ",titles) VALUES"
	return "CREATE TRIGGER IF NOT EXISTS network_keyword_watch_insert AFTER INSERT ON network_index_keywords BEGIN " + backfillKeyword + " END;" +
		"CREATE TRIGGER IF NOT EXISTS network_keyword_watch_delete AFTER DELETE ON network_index_keywords BEGIN " + clearKeyword + " END;" +
		"CREATE TRIGGER IF NOT EXISTS network_keyword_title_insert AFTER INSERT ON catalog_keywords WHEN EXISTS (SELECT 1 FROM network_index_keywords WHERE keyword=LOWER(NEW.keyword)) BEGIN " + addTitleKeyword + " END;" +
		"CREATE TRIGGER IF NOT EXISTS network_keyword_title_delete AFTER DELETE ON catalog_keywords WHEN EXISTS (SELECT 1 FROM network_index_keywords WHERE keyword=LOWER(OLD.keyword)) BEGIN " + removeTitleKeyword + " END;" +
		"CREATE TRIGGER IF NOT EXISTS network_keyword_title_update AFTER UPDATE OF key,keyword ON catalog_keywords " +
		"WHEN OLD.key IS NOT NEW.key OR OLD.keyword IS NOT NEW.keyword BEGIN " + removeTitleKeyword + addTitleKeyword + " END;" +
		"CREATE TRIGGER IF NOT EXISTS network_keyword_member_insert AFTER INSERT ON network_index_members WHEN EXISTS (SELECT 1 FROM network_index_keywords) BEGIN " +
		addMemberKeywords("(SELECT NEW.key AS key,NEW.scope AS scope,NEW.studio AS studio,NEW.eligible AS eligible,NEW.rating_rank AS rating_rank) m") + " END;" +
		"CREATE TRIGGER IF NOT EXISTS network_keyword_member_delete AFTER DELETE ON network_index_members WHEN EXISTS (SELECT 1 FROM network_index_keywords) BEGIN " + clearTitleKeywords + " END;" +
		"CREATE TRIGGER IF NOT EXISTS network_keyword_count_insert AFTER INSERT ON network_index_keyword_members BEGIN " +
		countInsert + "(" + newByKey + ",1)" + countKeywordUpsert + " END;" +
		"CREATE TRIGGER IF NOT EXISTS network_keyword_count_delete AFTER DELETE ON network_index_keyword_members BEGIN " +
		countInsert + "(" + oldByKey + ",-1)" + countKeywordUpsert + countKeywordDelete +
		" AND keyword=OLD.keyword AND scope=OLD.scope AND studio=OLD.studio AND eligible=OLD.eligible AND rating_rank=OLD.rating_rank; END;"
}

func postgresKeywordTriggers() string {
	row := func(name, event, table, body string) string {
		return postgresTriggerFunction(name, body) + "CREATE OR REPLACE TRIGGER " + name + " AFTER " + event + " ON " + table +
			" FOR EACH ROW EXECUTE FUNCTION " + name + "();"
	}
	statement := func(name, event, table, transition, body string) string {
		return postgresTriggerFunction(name, body) + "CREATE OR REPLACE TRIGGER " + name + " AFTER " + event + " ON " + table +
			" REFERENCING " + transition + " TABLE AS changed FOR EACH STATEMENT EXECUTE FUNCTION " + name + "();"
	}
	const memberJoin = "v.scope=x.scope AND v.studio=x.studio AND v.eligible=x.eligible AND v.rating_rank=x.rating_rank"
	counts := func(delta string) string {
		return "INSERT INTO network_index_keyword_counts(" + keywordDims + ",titles) SELECT " + keywordDims + "," + delta +
			" FROM changed GROUP BY " + keywordDims + " ORDER BY " + keywordDims + countKeywordUpsert
	}
	return row("network_keyword_watch_insert", "INSERT", "network_index_keywords", backfillKeyword) +
		row("network_keyword_watch_delete", "DELETE", "network_index_keywords", clearKeyword) +
		row("network_keyword_title", "INSERT OR DELETE OR UPDATE OF key,keyword", "catalog_keywords",
			"IF TG_OP='UPDATE' AND OLD.key=NEW.key AND OLD.keyword=NEW.keyword THEN RETURN NULL; END IF;"+
				"IF TG_OP<>'INSERT' AND EXISTS (SELECT 1 FROM network_index_keywords WHERE keyword=LOWER(OLD.keyword)) THEN PERFORM 1 FROM catalog_titles WHERE key=OLD.key FOR NO KEY UPDATE; "+removeTitleKeyword+" END IF;"+
				"IF TG_OP<>'DELETE' AND EXISTS (SELECT 1 FROM network_index_keywords WHERE keyword=LOWER(NEW.keyword)) THEN PERFORM 1 FROM catalog_titles WHERE key=NEW.key FOR NO KEY UPDATE; "+addTitleKeyword+" END IF;") +
		statement("network_keyword_member_insert", "INSERT", "network_index_members", "NEW", "IF EXISTS (SELECT 1 FROM network_index_keywords) THEN "+addMemberKeywords("changed m")+" END IF;") +
		statement("network_keyword_member_delete", "DELETE", "network_index_members", "OLD",
			"IF EXISTS (SELECT 1 FROM network_index_keywords) THEN "+
				"DELETE FROM network_index_keyword_members v USING changed x WHERE v.key=x.key AND v.scope=x.scope AND v.studio=x.studio; END IF;") +
		statement("network_keyword_count_insert", "INSERT", "network_index_keyword_members", "NEW", counts("COUNT(*)")) +
		statement("network_keyword_count_delete", "DELETE", "network_index_keyword_members", "OLD", counts("-COUNT(*)")+
			"DELETE FROM network_index_keyword_counts v USING (SELECT DISTINCT "+keywordDims+" FROM changed) x"+
			" WHERE v.titles=0 AND v.keyword=x.keyword AND "+memberJoin+";")
}

func postgresTriggerFunction(name, body string) string {
	return "CREATE FUNCTION " + name + "() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN " + body + " RETURN NULL; END $$;"
}

func init() {
	for _, table := range []string{"network_index_keywords", "network_index_keyword_members", "network_index_keyword_counts"} {
		store.RegisterLocalTable(table)
	}
}

// RegisterLibraryRuleFacets keeps sparse rule projections in sync with
// library and tab edits, including direct SQL writes and logical restores.
func RegisterLibraryRuleFacets() {
	const component = "network_index_rule_keywords"
	store.RegisterAfter(component, "network_index", "libraries")
	for _, d := range []store.Dialect{store.SQLite, store.Postgres} {
		view := "CREATE VIEW network_index_wanted_keywords AS " + wantedKeywords(d) + ";" +
			"CREATE VIEW network_index_wanted_rule_fields AS " + wantedRuleFields(d) + ";"
		refresh := "DELETE FROM network_index_keywords WHERE NOT EXISTS (SELECT 1 FROM network_index_wanted_keywords w WHERE w.keyword=network_index_keywords.keyword);" +
			"INSERT INTO network_index_keywords SELECT keyword FROM network_index_wanted_keywords WHERE true ON CONFLICT DO NOTHING;" +
			"DELETE FROM network_index_rule_fields WHERE NOT EXISTS (SELECT 1 FROM network_index_wanted_rule_fields w WHERE w.field=network_index_rule_fields.field);" +
			"INSERT INTO network_index_rule_fields SELECT field FROM network_index_wanted_rule_fields WHERE true ON CONFLICT DO NOTHING;"
		if d == store.SQLite {
			store.Register(component, 1, view+refresh+
				"CREATE TRIGGER IF NOT EXISTS network_keyword_library_insert AFTER INSERT ON libraries BEGIN "+refresh+" END;"+
				"CREATE TRIGGER IF NOT EXISTS network_keyword_library_delete AFTER DELETE ON libraries BEGIN "+refresh+" END;"+
				"CREATE TRIGGER IF NOT EXISTS network_keyword_library_update AFTER UPDATE OF rules,tabs,deleted ON libraries "+
				"WHEN OLD.rules IS NOT NEW.rules OR OLD.tabs IS NOT NEW.tabs OR OLD.deleted IS NOT NEW.deleted BEGIN "+refresh+" END;")
		} else {
			const lock = "LOCK TABLE catalog_titles,catalog_keywords,catalog_countries,catalog_studios,network_index_members IN SHARE ROW EXCLUSIVE MODE;"
			store.RegisterDialect(component, 1, store.Postgres, "LOCK TABLE libraries IN SHARE ROW EXCLUSIVE MODE;"+lock+view+refresh+
				postgresTriggerFunction("network_keyword_library", "IF TG_OP='UPDATE' AND OLD.rules=NEW.rules AND OLD.tabs=NEW.tabs AND OLD.deleted=NEW.deleted THEN RETURN NULL; END IF;"+lock+refresh)+
				"CREATE OR REPLACE TRIGGER network_keyword_library AFTER INSERT OR DELETE OR UPDATE OF rules,tabs,deleted ON libraries"+
				" FOR EACH ROW EXECUTE FUNCTION network_keyword_library();")
		}
	}
	tables := []string{"network_index_keywords", "network_index_keyword_members", "network_index_keyword_counts"}
	store.RegisterRestore("network_index_zzzz_keywords", func(context.Context, *sql.Tx) (func(context.Context, *sql.Tx) error, error) {
		return func(ctx context.Context, tx *sql.Tx) error {
			steps := []string{
				"DELETE FROM network_index_keyword_counts; DELETE FROM network_index_keyword_members; DELETE FROM network_index_keywords;",
				"INSERT INTO network_index_keywords SELECT keyword FROM network_index_wanted_keywords",
				addMemberKeywords("network_index_members m"),
				"INSERT INTO network_index_keyword_counts SELECT " + keywordDims + ",COUNT(*) FROM network_index_keyword_members GROUP BY " + keywordDims,
			}
			return restoreRuleProjections(ctx, tx, tables, steps)
		}, nil
	}, tables...)
	registerRuleFactsRestore()
}

func restoreRuleProjections(ctx context.Context, tx *sql.Tx, tables, steps []string) error {
	if store.RestoreDialect(ctx) == store.Postgres {
		return store.RebuildPostgresRestoreTables(ctx, tx, tables, steps...)
	}
	for _, step := range steps {
		if _, err := tx.ExecContext(ctx, step); err != nil {
			return err
		}
	}
	return nil
}

const pgLibraryRuleJSON = `jsonb_build_array(CAST(l.rules AS jsonb), CAST(COALESCE(NULLIF(l.tabs,''),'[]') AS jsonb))`
const sqliteLibraryRuleJSON = `json_array(json(CASE WHEN json_valid(l.rules) THEN l.rules ELSE '[]' END),json(CASE WHEN json_valid(l.tabs) THEN l.tabs ELSE '[]' END))`

func wantedKeywords(d store.Dialect) string {
	if d == store.Postgres {
		return `SELECT DISTINCT LOWER(BTRIM(v.value #>> '{}', E' \t\n\r\f\013')) AS keyword
 FROM libraries l
 CROSS JOIN LATERAL jsonb_path_query(
   ` + pgLibraryRuleJSON + `,
   'strict $.** ? (@.type() == "object" && exists (@.field) && @.field == "keyword").value'
 ) AS c(value)
 CROSS JOIN LATERAL jsonb_array_elements(CASE WHEN jsonb_typeof(c.value)='array' THEN c.value ELSE jsonb_build_array(c.value) END) v(value)
 WHERE l.deleted=0 AND jsonb_typeof(v.value)='string' AND BTRIM(v.value #>> '{}', E' \t\n\r\f\013')<>''`
	}
	return `SELECT DISTINCT LOWER(TRIM(v.value, ' '||CHAR(9,10,11,12,13))) AS keyword
 FROM libraries l
 CROSS JOIN json_tree(` + sqliteLibraryRuleJSON + `) c
 CROSS JOIN json_each(CASE WHEN c.type='object' THEN
   CASE json_type(c.value,'$.value') WHEN 'array' THEN json_extract(c.value,'$.value') ELSE json_array(json_extract(c.value,'$.value')) END
   ELSE '[]' END) v
 WHERE l.deleted=0 AND CASE WHEN c.type='object' THEN json_extract(c.value,'$.field')='keyword' END
   AND v.type='text' AND TRIM(v.value, ' '||CHAR(9,10,11,12,13))<>''
   AND v.value NOT GLOB '` + store.SQLiteNonASCIIGlob + `'`
}

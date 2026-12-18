package pluginitems

import (
	"context"
	"database/sql"
	"slices"
	"strconv"
	"strings"

	"github.com/braedonsaunders/ether/internal/plugins"
	"github.com/braedonsaunders/ether/internal/store"
)

var titleGenreAliases = []string{"genre", "genres", "tag", "tags"}

const projectedTextBackfill = "plugin_projected_text_backfill"
const projectedTextSeek = "plugin_projected_text_seek"

func extraTitleGenreFields(decl plugins.MediaKindMeta) []string {
	return slices.DeleteFunc(projectedGenreFields(decl), func(field string) bool {
		return slices.Contains(titleGenreAliases, field)
	})
}

func init() {
	const version = 74
	const tables = "CREATE TABLE plugin_title_genres (item_ref TEXT NOT NULL, genre TEXT NOT NULL);\n" +
		"CREATE INDEX plugin_title_genres_ref ON plugin_title_genres(item_ref);\n"
	const changedItem = "(SELECT NEW.item_ref AS item_ref, NEW.fields AS fields) i"
	sqliteInsert := insertTitleGenreIndex(false, changedItem)
	store.Register("pluginitems", version, tables+
		"CREATE INDEX plugin_title_genres_ascii ON plugin_title_genres(lower(genre),item_ref);\n"+
		"CREATE INDEX plugin_title_genres_unicode ON plugin_title_genres(unicode_lower(genre),item_ref) WHERE genre GLOB '"+store.SQLiteNonASCIIGlob+"';\n"+
		insertTitleGenreIndex(false, "plugin_items i")+`
CREATE TRIGGER plugin_title_genres_insert AFTER INSERT ON plugin_items BEGIN
`+sqliteInsert+` END;
CREATE TRIGGER plugin_title_genres_update AFTER UPDATE OF fields,item_ref ON plugin_items
WHEN OLD.fields IS NOT NEW.fields OR OLD.item_ref IS NOT NEW.item_ref BEGIN
DELETE FROM plugin_title_genres WHERE item_ref=OLD.item_ref;
`+sqliteInsert+` END;
CREATE TRIGGER plugin_title_genres_delete AFTER DELETE ON plugin_items BEGIN
DELETE FROM plugin_title_genres WHERE item_ref=OLD.item_ref;
END;`)
	store.RegisterDialect("pluginitems", version, store.Postgres, tables+
		"CREATE INDEX plugin_title_genres_fold ON plugin_title_genres(md5(lower(genre)),item_ref);\n"+
		insertTitleGenreIndex(true, "plugin_items i")+`
CREATE FUNCTION plugin_sync_title_genres() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
IF TG_OP='UPDATE' THEN
	IF OLD.fields=NEW.fields AND OLD.item_ref=NEW.item_ref THEN
		RETURN NULL;
	END IF;
END IF;
IF TG_OP<>'INSERT' THEN
	DELETE FROM plugin_title_genres WHERE item_ref=OLD.item_ref;
END IF;
IF TG_OP<>'DELETE' THEN
	`+insertTitleGenreIndex(true, changedItem)+`
END IF;
RETURN NULL;
END;
$$;
CREATE TRIGGER plugin_title_genres_sync AFTER INSERT OR UPDATE OF fields,item_ref OR DELETE ON plugin_items
FOR EACH ROW EXECUTE FUNCTION plugin_sync_title_genres();`)
	store.RegisterLocalTable("plugin_title_genres")
	store.RegisterRestore("pluginitems_title_genres", func(ctx context.Context, tx *sql.Tx) (func(context.Context, *sql.Tx) error, error) {
		return func(ctx context.Context, tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, "DELETE FROM plugin_title_genres;"+insertTitleGenreIndex(store.RestoreDialect(ctx) == store.Postgres, "plugin_items i"))
			return err
		}, nil
	}, "plugin_title_genres")
}

func insertTitleGenreIndex(pg bool, from string) string {
	const keys = "('genre','genres','tag','tags')"
	value := "trim(v.value)"
	source := " CROSS JOIN json_each(CASE WHEN json_valid(i.fields) THEN i.fields ELSE '{}' END) f CROSS JOIN json_each(CASE f.type WHEN 'array' THEN f.value WHEN 'text' THEN json_array(f.value) ELSE '[]' END) v"
	predicate := "v.type='text'"
	if pg {
		value = "trim(v#>>'{}')"
		source = " CROSS JOIN LATERAL jsonb_each(i.fields::jsonb) f CROSS JOIN LATERAL jsonb_array_elements(CASE jsonb_typeof(f.value) WHEN 'array' THEN f.value WHEN 'string' THEN jsonb_build_array(f.value) ELSE '[]'::jsonb END) vals(v)"
		predicate = "jsonb_typeof(v)='string'"
	}
	return "INSERT INTO plugin_title_genres(item_ref,genre) SELECT DISTINCT i.item_ref," + value + " FROM " + from + source +
		" WHERE f.key IN " + keys + " AND " + predicate + " AND " + value + "<>'';\n"
}

func titleGenrePredicate(d store.Dialect, extraFields, genres []string, byItem ...bool) (string, []any) {
	values := foldProjectionValues(genres)
	match, bind := store.FoldInSQL(d, "g.genre", values)
	if d == store.Postgres {
		// The hash keeps long labels outside PostgreSQL's btree tuple.
		// The original text predicate still resolves hash collisions.
		hashes := "md5(CAST(? AS TEXT))" + strings.Repeat(",md5(CAST(? AS TEXT))", len(values)-1)
		match = "md5(lower(g.genre)) IN (" + hashes + ") AND " + match
		bind = append(append([]any(nil), bind...), bind...)
	}
	sql := "i.item_ref IN (SELECT g.item_ref FROM plugin_title_genres g WHERE " + match + ")"
	if len(byItem) != 0 && byItem[0] {
		sql = "EXISTS (SELECT 1 FROM plugin_title_genres g WHERE g.item_ref=i.item_ref AND " + match + " LIMIT 1 OFFSET 0)"
	}
	if len(extraFields) > 0 {
		match, args := store.FoldInSQL(d, "g.value", values)
		sql = "(" + sql + " OR EXISTS (SELECT 1 FROM (" + projectedTextValues(d, extraFields) + ") g WHERE " + match + "))"
		bind = append(bind, args...)
	}
	return sql, bind
}

// Projected genre facts may come from manifest facets, even when those
// fields have no browse index. Index the raw text by item and field so a
// manifest change can choose a different projection without rewriting items.
func init() {
	const version = 87
	const table = "plugin_projected_text_facts"
	const ddl = "CREATE TABLE " + table + " (item_ref TEXT NOT NULL, field TEXT NOT NULL, value TEXT NOT NULL);\n" +
		"CREATE INDEX plugin_projected_text_facts_item_field ON " + table + "(item_ref,field);\n"
	const changed = "(SELECT NEW.item_ref AS item_ref, NEW.fields AS fields) i"
	sqliteInsert := insertProjectedTextFacts(false, changed)
	store.Register("pluginitems", version, ddl+insertProjectedTextFacts(false, "plugin_items i")+`
CREATE TRIGGER plugin_projected_text_insert AFTER INSERT ON plugin_items BEGIN
`+sqliteInsert+` END;
CREATE TRIGGER plugin_projected_text_update AFTER UPDATE OF fields,item_ref ON plugin_items
WHEN OLD.fields IS NOT NEW.fields OR OLD.item_ref IS NOT NEW.item_ref BEGIN
DELETE FROM plugin_projected_text_facts WHERE item_ref=OLD.item_ref;
`+sqliteInsert+` END;
CREATE TRIGGER plugin_projected_text_delete AFTER DELETE ON plugin_items BEGIN
DELETE FROM plugin_projected_text_facts WHERE item_ref=OLD.item_ref;
END;`)
	store.RegisterDialect("pluginitems", version, store.Postgres, `
CREATE TABLE IF NOT EXISTS plugin_projected_text_facts (
 item_ref TEXT COLLATE "C" NOT NULL, field TEXT COLLATE "C" NOT NULL, value TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS plugin_projected_text_written (seq BIGINT PRIMARY KEY);
`+projectedTextPostgresTrigger(true))
	store.Register(projectedTextBackfill, 1, "")
	store.RegisterAfterVersion(projectedTextBackfill, 1, "pluginitems", version)
	store.RegisterPostgresChunks(projectedTextBackfill, 1, backfillProjectedTextChunk)
	store.RegisterAfterVersion(projectedTextSeek, 1, projectedTextBackfill, 1)
	store.Register(projectedTextSeek, 1, "")
	store.RegisterDialect(projectedTextSeek, 1, store.Postgres,
		`CREATE INDEX IF NOT EXISTS plugin_projected_text_facts_item_field ON plugin_projected_text_facts(item_ref,field);`)
	store.RegisterLocalTable(table)
	store.RegisterRestore("pluginitems_projected_text", func(context.Context, *sql.Tx) (func(context.Context, *sql.Tx) error, error) {
		return func(ctx context.Context, tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, "DELETE FROM "+table+";"+insertProjectedTextFacts(store.RestoreDialect(ctx) == store.Postgres, "plugin_items i"))
			return err
		}, nil
	}, table)
}

func projectedTextPostgresTrigger(backfill bool) string {
	const changed = "(SELECT NEW.item_ref AS item_ref, NEW.fields AS fields) i"
	track := ""
	if backfill {
		// A write after the migration starts supplies its own complete
		// projection, so the backfill can skip it without duplicating facts.
		track = "INSERT INTO plugin_projected_text_written(seq) VALUES(NEW.seq) ON CONFLICT DO NOTHING;"
	}
	return `
CREATE OR REPLACE FUNCTION plugin_sync_projected_text() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
IF TG_OP='UPDATE' THEN
	IF OLD.fields=NEW.fields AND OLD.item_ref=NEW.item_ref THEN
		RETURN NULL;
	END IF;
END IF;
IF TG_OP<>'INSERT' THEN
	DELETE FROM plugin_projected_text_facts WHERE item_ref=OLD.item_ref;
END IF;
IF TG_OP<>'DELETE' THEN
	` + insertProjectedTextFacts(true, changed) + `
` + track + `
END IF;
RETURN NULL;
END;
$$;
DROP TRIGGER IF EXISTS plugin_projected_text_sync ON plugin_items;
CREATE TRIGGER plugin_projected_text_sync AFTER INSERT OR UPDATE OF fields,item_ref OR DELETE ON plugin_items
FOR EACH ROW EXECUTE FUNCTION plugin_sync_projected_text();`
}

func backfillProjectedTextChunk(ctx context.Context, tx *sql.Tx, cursor string) (string, bool, error) {
	const finish = "finish"
	if cursor == finish {
		// The finish cursor survives interruption between installing the
		// final trigger and publishing the schema migration receipt.
		_, err := tx.ExecContext(ctx, projectedTextPostgresTrigger(false)+`
DROP TABLE IF EXISTS plugin_projected_text_written;`)
		return cursor, err == nil, err
	}
	var after int64
	if cursor != "" {
		var err error
		after, err = strconv.ParseInt(cursor, 10, 64)
		if err != nil {
			return cursor, false, err
		}
	}
	// The indexed seq walk locks this batch until its facts and checkpoint
	// commit. Read the write markers in a fresh statement after locking.
	var last sql.NullInt64
	if err := tx.QueryRowContext(ctx, `
SELECT MAX(seq) FROM (
 SELECT seq FROM plugin_items WHERE seq>? ORDER BY seq LIMIT 512 FOR SHARE
) batch`, after).Scan(&last); err != nil {
		return cursor, false, err
	}
	if !last.Valid {
		return finish, false, nil
	}
	const source = `(SELECT p.item_ref,p.fields FROM plugin_items p WHERE p.seq>? AND p.seq<=?
 AND NOT EXISTS (SELECT 1 FROM plugin_projected_text_written w WHERE w.seq=p.seq)) i`
	if _, err := tx.ExecContext(ctx, insertProjectedTextFacts(true, source), after, last.Int64); err != nil {
		return cursor, false, err
	}
	return strconv.FormatInt(last.Int64, 10), false, nil
}

func insertProjectedTextFacts(pg bool, from string) string {
	const whitespace = "'\t\n\v\f\r \u0085\u00a0\u1680\u2000\u2001\u2002\u2003\u2004\u2005\u2006\u2007\u2008\u2009\u200a\u2028\u2029\u202f\u205f\u3000'"
	value := "trim(v.value," + whitespace + ")"
	source := " CROSS JOIN json_each(CASE WHEN json_valid(i.fields) THEN i.fields ELSE '{}' END) f CROSS JOIN json_each(CASE f.type WHEN 'array' THEN f.value WHEN 'text' THEN json_array(f.value) ELSE '[]' END) v"
	predicate := "v.type='text'"
	if pg {
		value = "btrim(v#>>'{}'," + whitespace + ")"
		source = " CROSS JOIN LATERAL jsonb_each(i.fields::jsonb) f CROSS JOIN LATERAL jsonb_array_elements(CASE jsonb_typeof(f.value) WHEN 'array' THEN f.value WHEN 'string' THEN jsonb_build_array(f.value) ELSE '[]'::jsonb END) vals(v)"
		predicate = "jsonb_typeof(v)='string'"
	}
	return "INSERT INTO plugin_projected_text_facts(item_ref,field,value) SELECT DISTINCT i.item_ref,f.key," + value +
		" FROM " + from + source + " WHERE " + predicate + " AND " + value + "<>'';\n"
}

package pluginitems

import (
	"context"
	"database/sql"
	"slices"
	"strings"

	"github.com/braedonsaunders/ether/internal/plugins"
	"github.com/braedonsaunders/ether/internal/store"
)

var titleGenreAliases = []string{"genre", "genres", "tag", "tags"}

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

package pluginitems

import (
	"context"
	"database/sql"
	"strings"

	"github.com/braedonsaunders/ether/internal/store"
)

func init() {
	for _, d := range []store.Dialect{store.SQLite, store.Postgres} {
		store.RegisterDialect("pluginitems", 78, d, shelfReleaseSchema(d))
	}
	store.RegisterLocalTable("plugin_shelf_text_release")
	store.RegisterRestore("pluginitems_shelf_text_release", func(ctx context.Context, tx *sql.Tx) (func(context.Context, *sql.Tx) error, error) {
		return func(ctx context.Context, tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, "DELETE FROM plugin_shelf_text_release;"+shelfReleaseInsert(""))
			return err
		}, nil
	}, "plugin_shelf_text_release")
}

func shelfReleaseInsert(predicate string) string {
	return `INSERT INTO plugin_shelf_text_release(item_ref,library_id,level,field,value,released)
		SELECT i.item_ref,i.library_id,i.level,f.field,f.v_text,i.released
		FROM plugin_item_fields f JOIN plugin_items i ON i.item_ref=f.item_ref
		WHERE f.v_int=0 AND f.v_text<>''` + predicate + ";"
}

func shelfReleaseSchema(d store.Dialect) string {
	value, refType := "value", "TEXT"
	if d == store.Postgres {
		value, refType = "(md5(value))", `TEXT COLLATE "C"`
	}
	ddl := `CREATE TABLE plugin_shelf_text_release (
		item_ref ` + refType + ` NOT NULL,
		library_id BIGINT NOT NULL, level TEXT NOT NULL, field TEXT NOT NULL,
		value TEXT NOT NULL, released BIGINT NOT NULL
	);
	CREATE UNIQUE INDEX plugin_shelf_text_release_ref ON plugin_shelf_text_release(item_ref,field,` + value + `);
	CREATE INDEX plugin_shelf_text_release_desc ON plugin_shelf_text_release(library_id,level,field,` + value + `,released DESC,item_ref);
	CREATE INDEX plugin_shelf_text_release_asc ON plugin_shelf_text_release(library_id,level,field,` + value + `,released,item_ref);
	` + shelfReleaseInsert("")
	const remove = `DELETE FROM plugin_shelf_text_release WHERE item_ref=OLD.item_ref AND field=OLD.field AND value=OLD.v_text;`
	add := shelfReleaseInsert(" AND f.item_ref=NEW.item_ref AND f.field=NEW.field AND f.v_text=NEW.v_text")
	return ddl +
		collectionDerivedTrigger(d, "plugin_item_fields", "INSERT", "shelf_release_add", "NEW.v_int=0 AND NEW.v_text<>''", add) +
		collectionDerivedTrigger(d, "plugin_item_fields", "DELETE", "shelf_release_remove", "OLD.v_int=0 AND OLD.v_text<>''", remove) +
		collectionDerivedTrigger(d, "plugin_item_fields", "UPDATE OF item_ref,field,v_text,v_int", "shelf_release_replace",
			"((OLD.v_int=0 AND OLD.v_text<>'') OR (NEW.v_int=0 AND NEW.v_text<>'')) AND ("+triggerColumnsChanged(d == store.Postgres, "item_ref,field,v_text,v_int")+")",
			"DELETE FROM plugin_shelf_text_release WHERE OLD.v_int=0 AND item_ref=OLD.item_ref AND field=OLD.field AND value=OLD.v_text;"+
				shelfReleaseInsert(" AND NEW.v_int=0 AND f.item_ref=NEW.item_ref AND f.field=NEW.field AND f.v_text=NEW.v_text")) +
		collectionDerivedTrigger(d, "plugin_items", "UPDATE OF library_id,level,released", "shelf_release_move",
			triggerColumnsChanged(d == store.Postgres, "library_id,level,released"),
			"UPDATE plugin_shelf_text_release SET library_id=NEW.library_id,level=NEW.level,released=NEW.released WHERE item_ref=NEW.item_ref;") +
		collectionDerivedTrigger(d, "plugin_items", "DELETE", "shelf_release_remove", "",
			"DELETE FROM plugin_shelf_text_release WHERE item_ref=OLD.item_ref;")
}

type shelfReleaseScope struct {
	level, field, value string
}

func (p browseQueryPlan) shelfReleasePage(isPG bool, cols, where string, args []any, order string, limit int) (string, []any) {
	scope := p.shelfRelease
	source := "plugin_shelf_text_release s"
	lookup := " CROSS JOIN plugin_items i INDEXED BY sqlite_autoindex_plugin_items_1 ON i.item_ref=s.item_ref"
	value := "s.value=?"
	params := []any{p.libraryID, scope.level, scope.field, scope.value}
	if isPG {
		lookup = " CROSS JOIN LATERAL (SELECT * FROM plugin_items WHERE item_ref=s.item_ref LIMIT 1) i"
		value = "md5(s.value)=md5(CAST(? AS TEXT)) AND s.value=?"
		params = append(params, scope.value)
	} else if strings.Contains(order, " DESC") {
		source += " INDEXED BY plugin_shelf_text_release_desc"
	} else {
		source += " INDEXED BY plugin_shelf_text_release_asc"
	}
	where = strings.ReplaceAll(where, "i.released", "s.released")
	order = strings.ReplaceAll(order, "i.", "s.")
	query := "SELECT " + cols + " FROM " + source + lookup +
		" WHERE s.library_id=? AND s.level=? AND s.field=? AND " + value +
		" AND (" + where + ") ORDER BY " + order + " LIMIT ?"
	return query, append(append(params, args...), limit)
}

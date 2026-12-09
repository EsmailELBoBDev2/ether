package pluginitems

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/braedonsaunders/ether/internal/store"
)

const collectionFacetInsert = `INSERT INTO plugin_collection_facets(collection_id,library_id,field,value,item_ref)
 SELECT r.collection_id,r.library_id,f.field,substr(f.v_text,1,384),r.item_ref
 FROM plugin_collection_items r JOIN plugin_item_fields f ON f.item_ref=r.source_ref
 WHERE r.live=1 AND f.v_text<>''`

func collectionFacetSchema(dialect store.Dialect) string {
	const schema = `
CREATE TABLE IF NOT EXISTS plugin_collection_facets (
 collection_id BIGINT NOT NULL, library_id BIGINT NOT NULL, field TEXT NOT NULL, value TEXT NOT NULL, item_ref TEXT NOT NULL,
 PRIMARY KEY(collection_id,library_id,field,value,item_ref)
);
CREATE INDEX IF NOT EXISTS plugin_collection_facet_member ON plugin_collection_facets(collection_id,item_ref,field,value);
CREATE TABLE IF NOT EXISTS plugin_collection_facet_counts (
 collection_id BIGINT NOT NULL, library_id BIGINT NOT NULL, field TEXT NOT NULL, value TEXT NOT NULL, total BIGINT NOT NULL,
 PRIMARY KEY(collection_id,library_id,field,value)
);
CREATE TABLE IF NOT EXISTS plugin_collection_rank_builds(collection_id BIGINT PRIMARY KEY);`
	const inc = `INSERT INTO plugin_collection_facet_counts VALUES(NEW.collection_id,NEW.library_id,NEW.field,NEW.value,1)
 ON CONFLICT(collection_id,library_id,field,value) DO UPDATE SET total=plugin_collection_facet_counts.total+1;`
	const matchOld = `collection_id=OLD.collection_id AND library_id=OLD.library_id AND field=OLD.field AND value=OLD.value`
	const dec = `UPDATE plugin_collection_facet_counts SET total=total-1 WHERE ` + matchOld + `;
 DELETE FROM plugin_collection_facet_counts WHERE ` + matchOld + ` AND total=0;`
	const addPick = collectionFacetInsert + ` AND r.collection_id=NEW.collection_id AND r.item_ref=NEW.item_ref ON CONFLICT DO NOTHING;`
	const removePick = `DELETE FROM plugin_collection_facets WHERE collection_id=OLD.collection_id AND item_ref=OLD.item_ref;`
	const addField = `INSERT INTO plugin_collection_facets(collection_id,library_id,field,value,item_ref)
 SELECT r.collection_id,r.library_id,NEW.field,substr(NEW.v_text,1,384),r.item_ref
 FROM plugin_collection_items r WHERE r.source_ref=NEW.item_ref AND r.live=1 AND NEW.v_text<>''
 ON CONFLICT DO NOTHING;`
	const removeField = `DELETE FROM plugin_collection_facets WHERE field=OLD.field AND value=substr(OLD.v_text,1,384)
 AND (collection_id,item_ref) IN (SELECT r.collection_id,r.item_ref FROM plugin_collection_items r WHERE r.source_ref=OLD.item_ref)
 AND NOT EXISTS(SELECT 1 FROM plugin_item_fields f WHERE f.item_ref=OLD.item_ref AND f.field=OLD.field AND f.v_text<>''
 AND substr(f.v_text,1,384)=substr(OLD.v_text,1,384));`
	const changedPick = `OLD.live<>NEW.live OR OLD.library_id<>NEW.library_id OR OLD.source_ref<>NEW.source_ref`
	ddl := schema
	for _, trigger := range []struct{ table, event, name, when, body string }{
		{"plugin_collection_facets", "INSERT", "count_add", "", inc},
		{"plugin_collection_facets", "DELETE", "count_remove", "", dec},
		{"plugin_collection_items", "INSERT", "facet_add", "NEW.live=1", addPick},
		{"plugin_collection_items", "DELETE", "facet_remove", "", removePick},
		{"plugin_collection_items", "UPDATE", "facet_change", changedPick, removePick + addPick},
		{"plugin_item_fields", "INSERT", "collection_facet_add", "NEW.v_text<>''", addField},
		{"plugin_item_fields", "DELETE", "collection_facet_remove", "OLD.v_text<>''", removeField},
		{"plugin_item_fields", "UPDATE", "collection_facet_change", "OLD.v_text<>'' OR NEW.v_text<>''", removeField + addField},
	} {
		if trigger.table == "plugin_item_fields" {
			ddl += collectionDerivedTrigger(dialect, trigger.table, trigger.event, trigger.name, trigger.when, trigger.body)
		} else {
			ddl += collectionIncrementalTrigger(dialect, trigger.table, trigger.event, trigger.name, trigger.when, trigger.body)
		}
	}
	return ddl
}

func init() {
	store.Register("pluginitems", 46, "SELECT 1;")
	for _, dialect := range []store.Dialect{store.SQLite, store.Postgres} {
		apply := func(ctx context.Context, tx *sql.Tx) error {
			if _, err := tx.ExecContext(ctx, collectionFacetSchema(dialect)); err != nil {
				return err
			}
			return seedCollectionFacets(ctx, tx)
		}
		if dialect == store.SQLite {
			store.RegisterSQLiteApply("pluginitems", 46, apply)
		} else {
			store.RegisterPostgresApply("pluginitems", 46, apply)
		}
	}
	store.RegisterLocalTable("plugin_collection_facets")
	store.RegisterLocalTable("plugin_collection_facet_counts")
	store.RegisterRestore("plugin_collection_facets", func(context.Context, *sql.Tx) (func(context.Context, *sql.Tx) error, error) {
		return func(ctx context.Context, tx *sql.Tx) error {
			return seedCollectionFacets(ctx, tx)
		}, nil
	})
}

func seedCollectionFacets(ctx context.Context, tx *sql.Tx) error {
	if _, err := tx.ExecContext(ctx, `INSERT INTO plugin_collection_rank_builds
	SELECT collection_id FROM plugin_collection_items UNION SELECT collection_id FROM plugin_collection_facets WHERE TRUE ON CONFLICT DO NOTHING`); err != nil {
		return err
	}
	if err := rebuildCollectionFacets(ctx, tx); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `DELETE FROM plugin_collection_rank_builds`)
	return err
}

func rebuildCollectionFacets(ctx context.Context, tx *sql.Tx) error {
	const scope = "collection_id IN (SELECT collection_id FROM plugin_collection_rank_builds)"
	_, err := tx.ExecContext(ctx, `
 DELETE FROM plugin_collection_facets WHERE `+scope+`;
 DELETE FROM plugin_collection_facet_counts WHERE `+scope+`;
 `+collectionFacetInsert+` AND r.`+scope+` ON CONFLICT DO NOTHING;
 INSERT INTO plugin_collection_facet_counts
 SELECT collection_id,library_id,field,value,COUNT(*) FROM plugin_collection_facets WHERE `+scope+`
 GROUP BY collection_id,library_id,field,value;`)
	return err
}

func collectionIncrementalTrigger(dialect store.Dialect, table, event, name, when, body string) string {
	row := "NEW"
	if event == "DELETE" {
		row = "OLD"
	}
	gate := "NOT EXISTS(SELECT 1 FROM plugin_collection_rank_builds WHERE collection_id=" + row + ".collection_id)"
	if dialect == store.Postgres {
		body = "IF " + gate + " THEN " + body + " END IF;"
	} else if when == "" {
		when = gate
	} else {
		when = "(" + when + ") AND " + gate
	}
	return collectionDerivedTrigger(dialect, table, event, name, when, body)
}

func collectionDerivedTrigger(dialect store.Dialect, table, event, suffix, predicate, body string) string {
	name := table + "_" + suffix
	when := ""
	if predicate != "" {
		when = " WHEN (" + predicate + ")"
	}
	if dialect == store.Postgres {
		return fmt.Sprintf(`CREATE OR REPLACE FUNCTION %[1]s() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN %[5]s RETURN NULL; END; $$;
DROP TRIGGER IF EXISTS %[1]s ON %[2]s;
CREATE TRIGGER %[1]s AFTER %[3]s ON %[2]s FOR EACH ROW%[4]s EXECUTE FUNCTION %[1]s();`, name, table, event, when, body)
	}
	return fmt.Sprintf(`DROP TRIGGER IF EXISTS %[1]s; CREATE TRIGGER %[1]s AFTER %[3]s ON %[2]s%[4]s BEGIN %[5]s END;`, name, table, event, when, body)
}

// A small necessary facet is cheaper to sort than walking the numeric order
// past unrelated members. The full rule is still applied to every candidate.
func (s *Service) collectionFacetDriver(ctx context.Context, q BrowseQuery, clauses []browseFacetClause) (*browseDriver, error) {
	var best *browseDriver
	for _, c := range clauses {
		if c.kind != clauseText || c.negate || len(c.vals) == 0 {
			continue
		}
		args := []any{q.CollectionID, int64(q.LibraryID), c.key}
		for _, val := range c.vals {
			chars := []rune(val)
			args = append(args, string(chars[:min(len(chars), 384)]))
		}
		where := `collection_id=? AND library_id=? AND field=? AND value IN (` + store.Placeholders(len(c.vals)) + ")"
		var total int
		if err := s.db.QueryRowContext(ctx, `SELECT COALESCE(SUM(total),0) FROM plugin_collection_facet_counts WHERE `+where, args...).Scan(&total); err != nil {
			return nil, err
		}
		if total <= 512 && (best == nil || total < best.estCount) {
			best = &browseDriver{cteSQL: `SELECT DISTINCT item_ref FROM plugin_collection_facets WHERE ` + where, cteArgs: args, estCount: total}
		}
	}
	return best, nil
}

func collectionFacetEntries(isPG bool, driver string) string {
	from := "(" + driver + ") facet CROSS JOIN plugin_collection_items r ON r.collection_id=? AND r.item_ref=facet.item_ref"
	if isPG {
		from = "(" + driver + ") facet CROSS JOIN LATERAL (SELECT * FROM plugin_collection_items WHERE collection_id=? AND item_ref=facet.item_ref LIMIT 1) r"
	}
	return collectionEntryJoin(isPG, from)
}

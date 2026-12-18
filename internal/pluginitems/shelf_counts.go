package pluginitems

import (
	"context"
	"database/sql"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
)

const shelfCountBackfill = `
INSERT INTO plugin_shelf_item_count(kind,item_ref,total)
	SELECT 'part',item_ref,COUNT(*) FROM plugin_item_parts GROUP BY item_ref;
INSERT INTO plugin_shelf_item_count(kind,item_ref,total)
	SELECT 'member',m.item_ref,COUNT(*) FROM plugin_item_members m
	JOIN plugin_items i ON i.item_ref=m.member_ref GROUP BY m.item_ref;
`

func init() {
	store.Register("plugin_shelf_projection_order", 2, "CREATE INDEX plugin_item_members_reverse ON plugin_item_members(member_ref,item_ref);")
	store.RegisterDialect("plugin_shelf_projection_order", 2, store.Postgres, `CREATE INDEX plugin_item_members_reverse ON plugin_item_members(member_ref COLLATE "C",item_ref);`)
	store.Register("plugin_shelf_projection_backfill", 2, "")
	store.RegisterDeferredPostgresApply("plugin_shelf_projection_backfill", 2, func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `LOCK TABLE plugin_items, plugin_item_members, plugin_item_parts IN SHARE MODE;
			DELETE FROM plugin_shelf_item_count;`+shelfCountBackfill)
		return err
	})
	store.Register("pluginitems", 79, shelfCountSchema(store.SQLite))
	store.RegisterDialect("pluginitems", 79, store.Postgres, shelfCountSchema(store.Postgres))
	store.RegisterLocalTable("plugin_shelf_item_count")
	store.RegisterRestore("pluginitems_shelf_item_count", func(ctx context.Context, tx *sql.Tx) (func(context.Context, *sql.Tx) error, error) {
		return func(ctx context.Context, tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, "DELETE FROM plugin_shelf_item_count;"+shelfCountBackfill)
			return err
		}, nil
	}, "plugin_shelf_item_count")
}

func shelfCountSchema(d store.Dialect) string {
	ref := "TEXT"
	if d == store.Postgres {
		ref = `TEXT COLLATE "C"`
	}
	ddl := `
CREATE TABLE plugin_shelf_item_count (
	kind TEXT NOT NULL, item_ref ` + ref + ` NOT NULL, total BIGINT NOT NULL,
	PRIMARY KEY(kind,item_ref)
);
`
	if d == store.SQLite {
		ddl += shelfCountBackfill
	}
	memberRef := "member_ref"
	if d == store.Postgres {
		memberRef += ` COLLATE "C"`
	}

	const prefix = "INSERT INTO plugin_shelf_item_count(kind,item_ref,total) "
	const update = " ON CONFLICT(kind,item_ref) DO UPDATE SET total=plugin_shelf_item_count.total+excluded.total;"
	const clear = "DELETE FROM plugin_shelf_item_count WHERE kind="
	const liveNew = "EXISTS(SELECT 1 FROM plugin_items WHERE item_ref=NEW.member_ref)"
	const liveOld = "EXISTS(SELECT 1 FROM plugin_items WHERE item_ref=OLD.member_ref)"
	partAdd := prefix + "VALUES('part',NEW.item_ref,1)" + update
	partRemove := "UPDATE plugin_shelf_item_count SET total=total-1 WHERE kind='part' AND item_ref=OLD.item_ref;" +
		clear + "'part' AND item_ref=OLD.item_ref AND total=0;"
	memberAdd := prefix + "SELECT 'member',NEW.item_ref,1 WHERE " + liveNew + update
	memberRemove := "UPDATE plugin_shelf_item_count SET total=total-1 WHERE kind='member' AND item_ref=OLD.item_ref AND " + liveOld + ";" +
		clear + "'member' AND item_ref=OLD.item_ref AND total=0;"
	activate := prefix + "SELECT 'member',item_ref,COUNT(*) FROM plugin_item_members WHERE " + memberRef + "=NEW.item_ref GROUP BY item_ref" + update
	deactivate := prefix + "SELECT 'member',item_ref,-COUNT(*) FROM plugin_item_members WHERE " + memberRef + "=OLD.item_ref GROUP BY item_ref" + update +
		clear + "'member' AND total=0 AND item_ref IN (SELECT item_ref FROM plugin_item_members WHERE " + memberRef + "=OLD.item_ref);"

	for _, trigger := range []struct{ table, event, name, when, body string }{
		{"plugin_item_parts", "INSERT", "shelf_count_add", "", partAdd},
		{"plugin_item_parts", "DELETE", "shelf_count_delete", "", partRemove},
		{"plugin_item_parts", "UPDATE OF item_ref", "shelf_count_move", triggerColumnsChanged(d == store.Postgres, "item_ref"), partRemove + partAdd},
		{"plugin_item_members", "INSERT", "shelf_count_add", "", memberAdd},
		{"plugin_item_members", "DELETE", "shelf_count_delete", "", memberRemove},
		{"plugin_item_members", "UPDATE OF item_ref,member_ref", "shelf_count_move", triggerColumnsChanged(d == store.Postgres, "item_ref,member_ref"), memberRemove + memberAdd},
		{"plugin_items", "INSERT", "shelf_count_activate", "", activate},
		{"plugin_items", "DELETE", "shelf_count_deactivate", "", deactivate},
	} {
		ddl += collectionDerivedTrigger(d, trigger.table, trigger.event, trigger.name, trigger.when, trigger.body)
	}
	return ddl
}

// ShelfItemCounts reads maintained part and live list-member counts only for
// the selected item keys. Missing tally rows mean the item has no children.
func (s *Service) ShelfItemCounts(ctx context.Context, refs []core.ItemRef) (members, parts map[core.ItemRef]int, err error) {
	if len(refs) == 0 {
		return nil, nil, nil
	}
	pg := store.DialectOf(s.db) == store.Postgres
	set, params := memberRefSource(pg, refs)
	query := "SELECT kind,item_ref,total FROM plugin_shelf_item_count WHERE kind IN ('member','part') AND item_ref IN (" + set + ")"
	if pg {
		ready, err := s.shelfProjectionReady(ctx, 2)
		if err != nil {
			return nil, nil, err
		}
		query = "SELECT counts.* FROM (" + set + ") wanted CROSS JOIN LATERAL (" +
			"SELECT kind,item_ref,total FROM plugin_shelf_item_count WHERE kind IN ('member','part') AND item_ref=wanted.item_ref OFFSET 0" +
			") counts"
		if !ready {
			query = "SELECT counts.* FROM (" + set + `) wanted CROSS JOIN LATERAL (
				SELECT 'part' AS kind,wanted.item_ref,(SELECT COUNT(*) FROM plugin_item_parts p WHERE p.item_ref=wanted.item_ref) AS total
				UNION ALL
				SELECT 'member',wanted.item_ref,(SELECT COUNT(*) FROM plugin_item_members m JOIN plugin_items i ON i.item_ref=m.member_ref
					WHERE m.item_ref=wanted.item_ref)
			) counts`
		}
	}
	rows, err := s.catalogueReader(ctx).QueryContext(ctx, query, params)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	members, parts = make(map[core.ItemRef]int), make(map[core.ItemRef]int)
	for rows.Next() {
		var kind string
		var ref core.ItemRef
		var count int
		if err := rows.Scan(&kind, &ref, &count); err != nil {
			return nil, nil, err
		}
		if kind == "member" {
			members[ref] = count
		} else {
			parts[ref] = count
		}
	}
	return members, parts, rows.Err()
}

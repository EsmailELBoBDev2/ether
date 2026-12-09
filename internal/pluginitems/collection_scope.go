package pluginitems

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
)

const collectionIndexDDL = `
CREATE TABLE IF NOT EXISTS plugin_collection_items (
    collection_id BIGINT NOT NULL,
    item_ref TEXT NOT NULL,
    library_id BIGINT NOT NULL,
    level TEXT NOT NULL,
    parent_ref TEXT NOT NULL,
    sort_title TEXT NOT NULL,
    added_at BIGINT NOT NULL,
    released BIGINT NOT NULL,
    year BIGINT NOT NULL,
    rating DOUBLE PRECISION NOT NULL,
    idx BIGINT NOT NULL,
    live INTEGER NOT NULL,
    PRIMARY KEY (collection_id, item_ref)
);
CREATE INDEX IF NOT EXISTS plugin_collection_ref_order ON plugin_collection_items(collection_id,library_id,item_ref) WHERE live=1;
CREATE INDEX IF NOT EXISTS plugin_collection_item_ref ON plugin_collection_items(item_ref);
CREATE TABLE IF NOT EXISTS plugin_collection_tallies (
    collection_id BIGINT NOT NULL,
    library_id BIGINT NOT NULL,
    level TEXT NOT NULL,
    root INTEGER NOT NULL,
    total BIGINT NOT NULL,
    PRIMARY KEY (collection_id,library_id,level,root)
);
CREATE TABLE IF NOT EXISTS plugin_collection_anchor_state (collection_id BIGINT PRIMARY KEY,valid INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS plugin_collection_revisions (
    collection_id BIGINT PRIMARY KEY,
    revision BIGINT NOT NULL
);
`

const collectionTallyAdd = `
INSERT INTO plugin_collection_tallies(collection_id,library_id,level,root,total)
SELECT collection_id,library_id,level,CASE WHEN parent_ref='' THEN 1 ELSE 0 END,1
FROM plugin_collection_items WHERE item_ref=NEW.item_ref AND live=1
ON CONFLICT(collection_id,library_id,level,root) DO UPDATE SET total=plugin_collection_tallies.total+1;
`
const collectionTallySubtract = `
UPDATE plugin_collection_tallies SET total=total-1
WHERE (collection_id,library_id,level,root) IN (
    SELECT collection_id,library_id,level,CASE WHEN parent_ref='' THEN 1 ELSE 0 END
    FROM plugin_collection_items WHERE item_ref=OLD.item_ref AND live=1
);
`

const collectionTallyRebuildSQL = `INSERT INTO plugin_collection_tallies(collection_id,library_id,level,root,total)
	SELECT collection_id,library_id,level,CASE WHEN parent_ref='' THEN 1 ELSE 0 END,COUNT(*) FROM plugin_collection_items`
const collectionTallyGroupSQL = ` GROUP BY collection_id,library_id,level,CASE WHEN parent_ref='' THEN 1 ELSE 0 END`

const invalidateCollectionAnchorsOnUpdate = `UPDATE plugin_collection_anchor_state SET valid=0
    WHERE valid=1 AND (OLD.library_id<>NEW.library_id OR OLD.level<>NEW.level OR OLD.parent_ref<>NEW.parent_ref
        OR OLD.sort_title<>NEW.sort_title OR OLD.added_at<>NEW.added_at OR OLD.released<>NEW.released
        OR OLD.year<>NEW.year OR OLD.rating<>NEW.rating OR OLD.idx<>NEW.idx)
    AND collection_id IN(SELECT collection_id FROM plugin_collection_items WHERE item_ref=OLD.item_ref);`
const invalidateCollectionAnchorsOnInsert = `UPDATE plugin_collection_anchor_state SET valid=0
    WHERE valid=1 AND collection_id IN(SELECT collection_id FROM plugin_collection_items WHERE item_ref=NEW.item_ref AND live=0);`
const invalidateCollectionAnchorsOnDelete = `UPDATE plugin_collection_anchor_state SET valid=0
    WHERE valid=1 AND collection_id IN(SELECT collection_id FROM plugin_collection_items WHERE item_ref=OLD.item_ref AND live=1);`

const collectionItemUpdate = `UPDATE plugin_collection_items
    SET library_id=NEW.library_id, level=NEW.level, parent_ref=NEW.parent_ref,
        sort_title=NEW.sort_title, added_at=NEW.added_at, released=NEW.released,
        year=NEW.year, rating=NEW.rating, idx=NEW.idx, live=1
    WHERE item_ref=NEW.item_ref;`

const collectionItemDelete = `UPDATE plugin_collection_items SET live=0 WHERE item_ref=OLD.item_ref;`
const collectionItemSortColumns = "library_id, level, parent_ref, sort_title, added_at, released, year, rating, idx"

func init() {
	store.Register("pluginitems", 36, `CREATE INDEX IF NOT EXISTS plugin_collection_ref_order ON plugin_collection_items(collection_id,library_id,item_ref) WHERE live=1;`)
	ddl := collectionIndexDDL
	for _, col := range []string{"sort_title", "added_at", "released", "year", "rating", "idx"} {
		for _, dir := range []string{"asc", "desc"} {
			ddl += fmt.Sprintf("CREATE INDEX IF NOT EXISTS plugin_collection_%s_%s ON plugin_collection_items(collection_id,library_id,%s %s,item_ref) WHERE live=1;\n", col, dir, col, dir)
		}
	}
	ddl += `CREATE INDEX IF NOT EXISTS plugin_collection_levels ON plugin_collection_items(collection_id,library_id,level,parent_ref) WHERE live=1;`
	const sqliteTriggers = `
DROP TRIGGER IF EXISTS plugin_collection_item_insert;
DROP TRIGGER IF EXISTS plugin_collection_item_update;
DROP TRIGGER IF EXISTS plugin_collection_item_delete;
CREATE TRIGGER plugin_collection_item_insert AFTER INSERT ON plugin_items BEGIN ` + invalidateCollectionAnchorsOnInsert + collectionItemUpdate + collectionTallyAdd + ` END;
CREATE TRIGGER plugin_collection_item_update AFTER UPDATE OF ` + collectionItemSortColumns + ` ON plugin_items BEGIN ` + invalidateCollectionAnchorsOnUpdate + collectionTallySubtract + collectionItemUpdate + collectionTallyAdd + ` END;
CREATE TRIGGER plugin_collection_item_delete AFTER DELETE ON plugin_items BEGIN ` + invalidateCollectionAnchorsOnDelete + collectionTallySubtract + collectionItemDelete + ` END;
`
	const pgTriggers = `
CREATE OR REPLACE FUNCTION plugin_sync_collection_item() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'DELETE' THEN
        ` + invalidateCollectionAnchorsOnDelete + collectionTallySubtract + collectionItemDelete + `
    ELSE
        IF TG_OP = 'UPDATE' THEN
            ` + invalidateCollectionAnchorsOnUpdate + collectionTallySubtract + `
        ELSE
            ` + invalidateCollectionAnchorsOnInsert + `
        END IF;
        ` + collectionItemUpdate + collectionTallyAdd + `
    END IF;
    RETURN NULL;
END;
$$;
DROP TRIGGER IF EXISTS plugin_collection_item_sync ON plugin_items;
CREATE TRIGGER plugin_collection_item_sync AFTER INSERT OR UPDATE OF ` + collectionItemSortColumns + ` OR DELETE ON plugin_items
    FOR EACH ROW EXECUTE FUNCTION plugin_sync_collection_item();
`
	pgDDL := strings.NewReplacer("item_ref TEXT", `item_ref TEXT COLLATE "C"`, "sort_title TEXT", `sort_title TEXT COLLATE "C"`).Replace(ddl)
	store.Register("pluginitems", 33, ddl+sqliteTriggers)
	store.RegisterDialect("pluginitems", 33, store.Postgres, pgDDL+pgTriggers)
	// Refresh trigger bodies on workspaces that already applied revision 33.
	store.Register("pluginitems", 38, sqliteTriggers)
	store.RegisterDialect("pluginitems", 38, store.Postgres, pgTriggers)
	store.RegisterLocalTable("plugin_collection_tallies")
	store.RegisterRestore("plugin_collection_tallies", func(context.Context, *sql.Tx) (func(context.Context, *sql.Tx) error, error) {
		return func(ctx context.Context, tx *sql.Tx) error {
			if _, err := tx.ExecContext(ctx, `DELETE FROM plugin_collection_tallies`); err != nil {
				return err
			}
			_, err := tx.ExecContext(ctx, collectionTallyRebuildSQL+` WHERE live=1`+collectionTallyGroupSQL)
			return err
		}, nil
	})
}

// ReplaceCollectionItemsTx publishes a collection's indexed browse scope
// atomically with its source membership. Only shared, ordinary item refs are
// supplied. Part keys have their own storage and never grant the parent item.
func (s *Service) ReplaceCollectionItemsTx(ctx context.Context, tx *sql.Tx, id int64, refs []core.ItemRef) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM plugin_collection_fields WHERE collection_id=?`, id); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM plugin_collection_items WHERE collection_id=?`, id); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM plugin_collection_tallies WHERE collection_id=?`, id); err != nil {
		return err
	}
	if len(refs) > 0 {
		var dialect = store.DialectOf(s.db)
		refSQL, arg := memberRefSource(dialect == store.Postgres, refs)
		from := collectionItemJoin(dialect == store.Postgres, "("+refSQL+") r")
		if _, err := tx.ExecContext(ctx, `INSERT INTO plugin_collection_items
			(collection_id,item_ref,library_id,level,parent_ref,sort_title,added_at,released,year,rating,idx,live)
			SELECT ?,i.item_ref,i.library_id,i.level,i.parent_ref,i.sort_title,i.added_at,i.released,i.year,i.rating,i.idx,1 FROM `+from, id, arg); err != nil {
			return err
		}
	}
	if len(refs) > 0 {
		if _, err := tx.ExecContext(ctx, collectionFieldRebuild+" AND r.collection_id=?", id); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, collectionTallyRebuildSQL+` WHERE collection_id=? AND live=1`+collectionTallyGroupSQL, id); err != nil {
			return err
		}
	}
	if err := rebuildCollectionAnchors(ctx, tx, id, len(refs) >= collectionAnchorStride); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO plugin_collection_revisions(collection_id,revision) VALUES(?,1)
		ON CONFLICT(collection_id) DO UPDATE SET revision=plugin_collection_revisions.revision+1`, id)
	return err
}

func (s *Service) CollectionRevision(ctx context.Context, id int64) (int64, error) {
	var revision int64
	err := s.db.QueryRowContext(ctx, `SELECT revision FROM plugin_collection_revisions WHERE collection_id=?`, id).Scan(&revision)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return revision, err
}

func collectionItemJoin(isPG bool, from string) string {
	if isPG {
		return from + " CROSS JOIN LATERAL (SELECT * FROM plugin_items WHERE item_ref=r.item_ref LIMIT 1) i"
	}
	return from + " CROSS JOIN plugin_items i INDEXED BY sqlite_autoindex_plugin_items_1 ON i.item_ref=r.item_ref"
}

func collectionIndexTable(isPG bool, orderBy string) string {
	from := "plugin_collection_items r"
	if !isPG {
		index := "plugin_collection_ref_order"
		if strings.Contains(orderBy, ",") {
			fields := strings.Fields(orderBy)
			column := strings.TrimPrefix(fields[0], "i.")
			index = "plugin_collection_" + column + "_asc"
		}
		from += " INDEXED BY " + index
	}
	return from
}

func collectionIndexSource(isPG bool, orderBy string) string {
	if orderBy == "" {
		return collectionItemJoin(isPG, "plugin_collection_items r")
	}
	return collectionItemJoin(isPG, collectionIndexTable(isPG, orderBy))
}

func (p browseQueryPlan) collectionWindowSQL(isPG bool, orderBy, keyset string, keyArgs []any, limit int) (string, []any) {
	where, args := collectionPredicate(p.collectionID, p.libraryID)
	order := strings.ReplaceAll(orderBy, "i.", "r.")
	if strings.Contains(order, " DESC,") {
		order = strings.Replace(order, "r.item_ref ASC", "r.item_ref DESC", 1)
	}
	return "SELECT r.* FROM " + collectionIndexTable(isPG, orderBy) + " WHERE " + where + keyset + " ORDER BY " + order + " LIMIT ?",
		append(append(args, keyArgs...), limit)
}

// collectionWindowCursor reaches only the fixed window's boundary. It lets a
// caller continue after a window whose members all failed visibility checks.
func (s *Service) collectionWindowCursor(ctx context.Context, p browseQueryPlan, order, keyset string, args []any, col, kind string, desc bool) (string, error) {
	window, params := p.collectionWindowSQL(store.DialectOf(s.db) == store.Postgres, order, keyset, args, CollectionSearchBudget+1)
	rows, err := s.db.QueryContext(ctx, "SELECT item_ref,"+col+" FROM ("+window+") candidates LIMIT 2 OFFSET ?", append(params, CollectionSearchBudget-1)...)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	if !rows.Next() {
		return "", rows.Err()
	}
	var ref string
	var v browseSortValue
	var value any = &v.Int
	if kind == "str" {
		value = &v.Str
	}
	if kind == "float" {
		value = &v.Float
	}
	if err := rows.Scan(&ref, value); err != nil {
		return "", err
	}
	if !rows.Next() {
		return "", rows.Err()
	}
	return encodeBrowseCursor(newBrowseCursor(col, desc, ref, v)), nil
}

func collectionPredicate(collectionID int64, libraryID core.LibraryID) (string, []any) {
	return "r.collection_id=? AND r.library_id=? AND r.live=1", []any{collectionID, int64(libraryID)}
}

// CollectionSearchBudget bounds search work independently of collection size.
// Both engines rank only this deterministic window of members.
const CollectionSearchBudget = 2048

func collectionSearchSource(isPG bool, q SearchQuery) (string, []any) {
	from := "plugin_collection_items"
	if !isPG {
		from += " INDEXED BY plugin_collection_ref_order"
	}
	window := `(SELECT item_ref FROM ` + from + `
		WHERE collection_id=? AND live=1 AND library_id=?
		ORDER BY item_ref LIMIT ?) r`
	return collectionItemJoin(isPG, window), []any{q.CollectionID, int64(q.LibraryID), CollectionSearchBudget}
}

func (s *Service) collectionBrowseTally(ctx context.Context, q BrowseQuery, parentRef, level string) (browseTallyInfo, error) {
	if parentRef != "" || !q.Policy.Passive() || !q.ScopePolicy.Passive() || !q.TabPolicy.Passive() || q.Hidden ||
		q.PersonID > 0 || q.Watched != nil || q.MaxContentRating != "" || len(q.ExcludeKeys) > 0 || q.ReleaseFrom != nil ||
		hasActiveFacets(q.Facets) || hasActiveFacets(q.AllFacets) || hasActiveFacets(q.ExcludeFacets) ||
		hasActiveAnyGroups(q.AnyGroups) || len(q.Empty) > 0 || hasActiveExcludeQuery(q.ExcludeQuery) {
		return browseTallyInfo{}, nil
	}
	query := `SELECT COALESCE(SUM(total),0) FROM plugin_collection_tallies WHERE collection_id=? AND library_id=?`
	args := []any{q.CollectionID, int64(q.LibraryID)}
	switch {
	case len(q.Levels) > 0:
		query += " AND level IN (" + store.Placeholders(len(q.Levels)) + ")"
		for _, lv := range q.Levels {
			args = append(args, strings.TrimSpace(lv))
		}
	case level != "":
		query += " AND level=?"
		args = append(args, level)
	case !q.AnyLevel:
		query += " AND root=1"
	}
	var tally browseTallyInfo
	err := s.db.QueryRowContext(ctx, query, args...).Scan(&tally.total)
	tally.totalExact = err == nil
	return tally, err
}

// CollectionMemberTally reads the build's stored item count for this level
// selection. Consumers use it only as an estimate when applying policies.
func (s *Service) CollectionMemberTally(ctx context.Context, q BrowseQuery) (int, error) {
	tally, err := s.collectionBrowseTally(ctx, BrowseQuery{CollectionID: q.CollectionID, LibraryID: q.LibraryID,
		Level: q.Level, Levels: q.Levels, AnyLevel: q.AnyLevel}, "", q.Level)
	return tally.total, err
}

// LegacyKindSections returns the original plugin libraries in their persisted
// registration identity. Derived collection libraries are not kind rows.
func (s *Service) LegacyKindSections(ctx context.Context) (map[int]core.MediaType, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT library_id,plugin_id,kind_key FROM plugin_kinds WHERE library_id>0 ORDER BY library_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[int]core.MediaType)
	for rows.Next() {
		var id int
		var plugin, kind string
		if err := rows.Scan(&id, &plugin, &kind); err != nil {
			return nil, err
		}
		out[id] = core.PluginMediaType(plugin, kind)
	}
	return out, rows.Err()
}

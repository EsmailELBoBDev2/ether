package pluginitems

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/plugins"
	"github.com/braedonsaunders/ether/internal/store"
)

const pluginProjectionRepair = "plugin_item_projection_repair"

func init() {
	const component = pluginProjectionRepair
	store.RegisterAfter(component, "pluginitems")
	store.Register(component, 1, "")
	store.RegisterSQLiteApply(component, 1, func(ctx context.Context, tx *sql.Tx) error {
		return repairPluginProjectionsTx(ctx, tx, false)
	})
	store.RegisterPostgresChunks(component, 1, func(ctx context.Context, tx *sql.Tx, cursor string) (string, bool, error) {
		return repairPluginProjectionChunk(ctx, tx, true, cursor)
	})
}

type projectionRepairCursor struct {
	Plugin, Kind, Item string
	Orphans            bool
}

func repairPluginProjectionsTx(ctx context.Context, tx *sql.Tx, isPG bool) error {
	for cursor := ""; ; {
		next, done, err := repairPluginProjectionChunk(ctx, tx, isPG, cursor)
		if err != nil || done {
			return err
		}
		cursor = next
	}
}

func repairPluginProjectionChunk(ctx context.Context, tx *sql.Tx, isPG bool, cursor string) (string, bool, error) {
	var pos projectionRepairCursor
	if cursor != "" {
		if err := json.Unmarshal([]byte(cursor), &pos); err != nil {
			return cursor, false, err
		}
	}
	advance := func() (string, bool, error) {
		next, err := json.Marshal(pos)
		return string(next), false, err
	}
	missing := `NOT EXISTS (SELECT 1 FROM plugin_item_fts f WHERE f.rowid=plugin_items.seq)
		AND (trim(title)<>'' OR fields<>'{}')`
	if isPG {
		missing = `title_fold IS NULL OR (search_tsv=''::tsvector AND (title<>'' OR fields<>'{}'))`
	}
	if pos.Orphans {
		next, done, err := repairOrphanProjectionChunk(ctx, tx, isPG, pos.Item, missing)
		if err != nil || done {
			return cursor, done, err
		}
		pos.Item = next
		return advance()
	}

	query := `SELECT plugin_id,kind_key,library_id,decl,fts_version FROM plugin_kinds`
	var args []any
	if cursor != "" {
		op := ">"
		if pos.Item != "" {
			op = ">="
		}
		query += ` WHERE (plugin_id,kind_key)` + op + ` (?,?)`
		args = append(args, pos.Plugin, pos.Kind)
	}
	query += ` ORDER BY plugin_id,kind_key LIMIT 1`
	if isPG {
		query += " FOR UPDATE"
	}
	var k pendingKindRow
	var lib, version int64
	err := tx.QueryRowContext(ctx, query, args...).Scan(&k.pluginID, &k.kindKey, &lib, &k.declJSON, &version)
	if errors.Is(err, sql.ErrNoRows) {
		pos = projectionRepairCursor{Orphans: true}
		return advance()
	}
	if err != nil {
		return cursor, false, err
	}
	if pos.Plugin != k.pluginID || pos.Kind != k.kindKey {
		pos = projectionRepairCursor{Plugin: k.pluginID, Kind: k.kindKey}
	}
	k.libraryID = core.LibraryID(lib)
	var decl plugins.MediaKindMeta
	if err := json.Unmarshal([]byte(k.declJSON), &decl); err != nil {
		// As with the legacy repair, an unreadable declaration does not
		// block healthy plugin kinds from upgrading.
		pos.Item = ""
		return advance()
	}
	var candidate string
	var fields []any
	if version >= currentFTSVersion {
		candidate = " AND (" + missing
		for _, field := range decl.Fields {
			if isArtistStringField(field) {
				fields = append(fields, field.Key)
			}
		}
		if len(fields) != 0 {
			candidate += ` OR EXISTS (SELECT 1 FROM plugin_item_fields f WHERE f.item_ref=plugin_items.item_ref
				AND f.v_text<>'' AND f.v_int=0 AND f.field IN (` + store.Placeholders(len(fields)) + `))`
		}
		candidate += ")"
	}
	// Use the same presence lock and projection diff as item writes.
	if err := lockFieldPresence(ctx, tx, isPG, k.libraryID); err != nil {
		return cursor, false, err
	}
	_, next, done, write, err := planKindReindexChunk(ctx, tx, isPG, true, k.pluginID, k.kindKey, k.libraryID, decl, pos.Item, 64, candidate, fields)
	if err != nil {
		return cursor, false, err
	}
	if write != nil {
		if err := write(ctx, tx); err != nil {
			return cursor, false, err
		}
		dialect := store.SQLite
		if isPG {
			dialect = store.Postgres
		}
		if err := maintainShelfAdmissions(ctx, tx, dialect, k.libraryID); err != nil {
			return cursor, false, err
		}
	}
	pos.Item = next
	if done {
		drift, err := hasParentTallyDrift(ctx, tx, k.libraryID, decl)
		if err != nil {
			return cursor, false, err
		}
		if drift {
			if err := rebuildKindParentTallyForKindTx(ctx, tx, k.pluginID, k.kindKey, k.libraryID, decl); err != nil {
				return cursor, false, err
			}
		}
		if version < currentFTSVersion {
			if _, err := tx.ExecContext(ctx, `UPDATE plugin_kinds SET fts_version=? WHERE plugin_id=? AND kind_key=?`,
				currentFTSVersion, k.pluginID, k.kindKey); err != nil {
				return cursor, false, err
			}
		}
		pos.Item = ""
	}
	return advance()
}

func repairOrphanProjectionChunk(ctx context.Context, tx *sql.Tx, isPG bool, cursor, missing string) (string, bool, error) {
	rows, err := tx.QueryContext(ctx, `SELECT item_ref,seq,library_id,title FROM plugin_items WHERE item_ref>? AND (`+missing+`)
		AND NOT EXISTS (SELECT 1 FROM plugin_kinds k WHERE k.plugin_id=plugin_items.plugin_id AND k.kind_key=plugin_items.kind_key)
		ORDER BY item_ref LIMIT 64`, cursor)
	if err != nil {
		return cursor, false, err
	}
	var batch []reindexFTSWrite
	for rows.Next() {
		var r reindexFTSWrite
		if err := rows.Scan(&r.itemRef, &r.seq, &r.libraryID, &r.title); err != nil {
			rows.Close()
			return cursor, false, err
		}
		batch = append(batch, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return cursor, false, err
	}
	if len(batch) == 0 {
		return cursor, true, nil
	}
	if err := writeReindexFTS(ctx, tx, isPG, batch); err != nil {
		return cursor, false, err
	}
	return batch[len(batch)-1].itemRef, false, nil
}

func hasParentTallyDrift(ctx context.Context, q queryer, lib core.LibraryID, decl plugins.MediaKindMeta) (bool, error) {
	if lib <= 0 {
		return false, nil
	}
	// A members/playlist level may have no parent even if it is not the
	// first level. Only items at a level with a parent enter the tally.
	var childLevels []any
	for _, level := range decl.Levels {
		if decl.LevelParent(level.Key) != "" {
			childLevels = append(childLevels, level.Key)
		}
	}
	if len(childLevels) == 0 {
		return false, nil
	}
	var children, tallied int64
	if err := q.QueryRowContext(ctx, `SELECT COALESCE(SUM(n),0) FROM plugin_item_tally
		WHERE library_id=? AND level IN (`+store.Placeholders(len(childLevels))+`)`,
		append([]any{int64(lib)}, childLevels...)...).Scan(&children); err != nil {
		return false, err
	}
	err := q.QueryRowContext(ctx, `SELECT COALESCE(SUM(child_count),0) FROM plugin_item_parent_tally WHERE library_id=?`, int64(lib)).Scan(&tallied)
	return children != tallied, err
}

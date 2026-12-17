package pluginitems

import (
	"context"
	"encoding/json"
	"strconv"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
)

// ConsoleTallies reads maintained counts for the plugin libraries in the
// owner's list and the total stored item count for each plugin shown there.
func (s *Service) ConsoleTallies(ctx context.Context, libraries []core.Library) (map[core.LibraryID]map[string]int, map[string]int, error) {
	levels := make(map[core.LibraryID]map[string]int)
	plugins := make(map[string]int)
	var keys [][2]string
	for _, lib := range libraries {
		if lib.Source == core.LibraryPlugin {
			keys = append(keys, [2]string{strconv.FormatInt(int64(lib.ID), 10), lib.PluginID})
			levels[lib.ID] = make(map[string]int)
			plugins[lib.PluginID] = 0
		}
	}
	if len(keys) == 0 {
		return levels, plugins, nil
	}
	raw, err := json.Marshal(keys)
	if err != nil {
		return nil, nil, err
	}
	wanted := `SELECT CAST(json_extract(value,'$[0]') AS INTEGER), json_extract(value,'$[1]') FROM json_each(?)`
	if store.DialectOf(s.db) == store.Postgres {
		wanted = `SELECT CAST(value->>0 AS BIGINT), value->>1 FROM json_array_elements(CAST(? AS JSON))`
	}
	rows, err := s.db.QueryContext(ctx, `WITH wanted(library_id,plugin_id) AS (`+wanted+`)
		SELECT t.library_id,t.level,'',t.n FROM wanted w JOIN plugin_item_tally t ON t.library_id=w.library_id
		UNION ALL
		SELECT 0,'',k.plugin_id,COALESCE(SUM(t.n),0)
		FROM (SELECT DISTINCT plugin_id FROM wanted) w
		JOIN plugin_kinds k ON k.plugin_id=w.plugin_id
		JOIN plugin_item_tally t ON t.library_id=k.library_id GROUP BY k.plugin_id`, string(raw))
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id core.LibraryID
		var level, plugin string
		var count int
		if err := rows.Scan(&id, &level, &plugin, &count); err != nil {
			return nil, nil, err
		}
		if plugin != "" {
			plugins[plugin] = count
		} else {
			levels[id][level] = count
		}
	}
	return levels, plugins, rows.Err()
}

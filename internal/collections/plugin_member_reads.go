package collections

import (
	"context"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
)

// SharedPluginPartTokens seeks directly to a shared part's dense position.
func (s *Service) SharedPluginPartTokens(ctx context.Context, id int64, plugin, kind string, offset, limit int, title, desc bool) ([]string, int, error) {
	var count int
	if err := s.db.QueryRowContext(ctx, `SELECT COALESCE((SELECT part_pos+1 FROM collections_plugin_members
		WHERE spec_id=? AND plugin_id=? AND kind_key=? AND part_pos>=0 ORDER BY part_pos DESC LIMIT 1),0)`,
		id, plugin, kind).Scan(&count); err != nil {
		return nil, 0, err
	}
	if offset >= count || limit <= 0 {
		return nil, count, nil
	}
	column, direction, op := "part_pos", "ASC", ">="
	if title {
		column = "part_title_pos"
	}
	if desc {
		offset, direction, op = count-1-offset, "DESC", "<="
	}
	rows, err := s.db.QueryContext(ctx, `SELECT token FROM collections_plugin_members
		WHERE spec_id=? AND plugin_id=? AND kind_key=? AND `+column+`>=0 AND `+column+op+`?
		ORDER BY `+column+" "+direction+` LIMIT ?`, id, plugin, kind, offset, limit)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	tokens := make([]string, 0, min(limit, count))
	for rows.Next() {
		var token string
		if err := rows.Scan(&token); err != nil {
			return nil, 0, err
		}
		tokens = append(tokens, token)
	}
	return tokens, count, rows.Err()
}

// MatchSharedPluginTokens seeks each requested token in the covering scope
// index. It does not walk the collection's other members.
func (s *Service) MatchSharedPluginTokens(ctx context.Context, id int64, plugin, kind string, tokens []string) (map[string]bool, error) {
	out := make(map[string]bool)
	for chunk := range store.Chunks(tokens, 400) {
		args := []any{id, plugin, kind}
		for _, token := range chunk {
			args = append(args, token)
		}
		rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT token FROM collections_plugin_members
			WHERE spec_id=? AND plugin_id=? AND kind_key=? AND shared=1 AND token IN (`+store.Placeholders(len(chunk))+`)`, args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var token string
			if err := rows.Scan(&token); err != nil {
				rows.Close()
				return nil, err
			}
			out[token] = true
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

// SharedOwnerMembers reads existing member identities without inspecting a
// provider's storage. Consumers resolve them through the provider's API.
func (s *Service) SharedOwnerMembers(ctx context.Context, ids []int64) (map[int64][]core.RatingKey, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	rows, err := s.loadRows(ctx)
	if err != nil {
		return nil, err
	}
	owners := make(map[int64]bool, len(rows))
	for _, row := range rows {
		if row.owner == 0 {
			owners[row.id] = true
		}
	}
	allowed := make([]int64, 0, len(ids))
	for _, id := range ids {
		if owners[id] {
			allowed = append(allowed, id)
		}
	}
	keys, _, unshared, err := s.loadMembersManyWithRefs(ctx, allowed)
	if err != nil {
		return nil, err
	}
	for id, members := range keys {
		shared := members[:0]
		for _, key := range members {
			if !unshared[id][key] {
				shared = append(shared, key)
			}
		}
		keys[id] = shared
	}
	return keys, nil
}

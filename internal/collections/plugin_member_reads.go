package collections

import (
	"context"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
)

// SharedPluginTokens returns the shared picks for one registered kind.
// Tokens are item references or the stable numeric keys of picked parts.
func (s *Service) SharedPluginTokens(ctx context.Context, id int64, plugin, kind string) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT token FROM collections_plugin_members
		WHERE spec_id=? AND plugin_id=? AND kind_key=? AND shared=1 ORDER BY token`, id, plugin, kind)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	tokens := make([]string, 0)
	for rows.Next() {
		var token string
		if err := rows.Scan(&token); err != nil {
			return nil, err
		}
		tokens = append(tokens, token)
	}
	return tokens, rows.Err()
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

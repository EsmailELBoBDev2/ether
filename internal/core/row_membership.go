package core

import "context"

// RowKeyScope accepts titles in source order. A zero limit keeps all matches.
type RowKeyScope struct {
	Limit int
	Match func(context.Context, []RatingKey) (map[RatingKey]bool, error)
}

// RowKeySelection contains the ordered union and each scope's ordered matches.
// Exhausted means the walk reached the end of the source.
type RowKeySelection struct {
	Keys      []RatingKey
	Scopes    [][]RatingKey
	Exhausted bool
}

// WalkRowKeys checks membership in batches and stops once all quotas are filled.
func WalkRowKeys(ctx context.Context, keys []RatingKey, scopes []RowKeyScope) (RowKeySelection, error) {
	out := RowKeySelection{Scopes: make([][]RatingKey, len(scopes))}
	seen := make(map[RatingKey]bool)
	batch := make([]RatingKey, 0, 200)
	for start := 0; start < len(keys); start += cap(batch) {
		if err := ctx.Err(); err != nil {
			return RowKeySelection{}, err
		}
		batch = batch[:0]
		for _, key := range keys[start:min(start+cap(batch), len(keys))] {
			if !seen[key] {
				seen[key] = true
				batch = append(batch, key)
			}
		}
		if len(batch) == 0 {
			continue
		}
		matches := make([]map[RatingKey]bool, len(scopes))
		for i, scope := range scopes {
			if scope.Limit > 0 && len(out.Scopes[i]) >= scope.Limit {
				continue
			}
			found, err := scope.Match(ctx, batch)
			if err != nil {
				return RowKeySelection{}, err
			}
			matches[i] = found
		}
		for _, key := range batch {
			selected := false
			for i, scope := range scopes {
				if matches[i][key] && (scope.Limit == 0 || len(out.Scopes[i]) < scope.Limit) {
					out.Scopes[i] = append(out.Scopes[i], key)
					selected = true
				}
			}
			if selected {
				out.Keys = append(out.Keys, key)
			}
		}
		full := true
		for i, scope := range scopes {
			if scope.Limit == 0 || len(out.Scopes[i]) < scope.Limit {
				full = false
				break
			}
		}
		if full {
			out.Exhausted = start+cap(batch) >= len(keys)
			return out, nil
		}
	}
	out.Exhausted = true
	return out, nil
}

package personalize

import (
	"context"

	"github.com/braedonsaunders/ether/internal/core"
)

// rowLibraryScope resolves a known library to its media type and, when
// configured, its explicit membership. An empty successful result is valid.
func (e *Engine) rowLibraryScope(lib core.PageLibrary, limit int, mediaType func(core.RatingKey) core.MediaType) core.RowKeyScope {
	return core.RowKeyScope{Limit: limit, Match: func(ctx context.Context, keys []core.RatingKey) (map[core.RatingKey]bool, error) {
		typed := make([]core.RatingKey, 0, len(keys))
		for _, key := range keys {
			if lib.MediaType == "" || mediaType(key) == lib.MediaType {
				typed = append(typed, key)
			}
		}
		if len(typed) == 0 {
			return nil, nil
		}
		if e.opts.LibraryMembers != nil {
			members, _, scoped, err := e.opts.LibraryMembers(ctx, lib.ID, typed)
			if scoped || err != nil {
				return members, err
			}
		}
		members := make(map[core.RatingKey]bool, len(typed))
		for _, key := range typed {
			members[key] = true
		}
		return members, nil
	}}
}

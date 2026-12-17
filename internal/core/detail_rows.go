package core

import "context"

func IsDetailCollectionRow(id string) bool { return id == "movie.collection" }

func IsTMDBMatchRow(id string) bool {
	switch id {
	case "movie.similar", "tv.similar", "movie.recommendations", "tv.recommendations":
		return true
	}
	return false
}

type detailCollectionPolicyKey struct{}

// WithDetailCollectionPolicy evaluates membership without applying the
// discovery release gate. Viewer rules and library access still apply.
func WithDetailCollectionPolicy(ctx context.Context) context.Context {
	return context.WithValue(ctx, detailCollectionPolicyKey{}, true)
}

func DetailCollectionPolicy(ctx context.Context) bool {
	enabled, _ := ctx.Value(detailCollectionPolicyKey{}).(bool)
	return enabled
}

// LimitDetailCollection keeps the opened film in a count-limited shelf
// while retaining its position relative to the other displayed films.
func LimitDetailCollection(items []Title, current RatingKey, limit int) []Title {
	if limit <= 0 || len(items) <= limit {
		return items
	}
	for _, item := range items[limit:] {
		if item.Key == current {
			out := append([]Title(nil), items[:limit-1]...)
			return append(out, item)
		}
	}
	return items[:limit]
}

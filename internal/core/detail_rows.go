package core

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

package plex

import "github.com/braedonsaunders/ether/internal/frontends/plex/model"

func uniqueHubSearchMovies(hubs []model.Hub) {
	seen := make(map[string]bool)
	filter := func(hub *model.Hub) {
		before := len(hub.Metadata)
		hub.Metadata = uniqueSearchMovies(hub.Metadata, seen, func(row *model.Metadata) *model.Metadata { return row })
		hub.Size -= before - len(hub.Metadata)
	}
	// Keep a library movie in the Movies hub regardless of display order.
	for i := range hubs {
		if hubs[i].HubIdentifier == "movie" {
			filter(&hubs[i])
		}
	}
	for i := range hubs {
		if hubs[i].HubIdentifier != "movie" {
			filter(&hubs[i])
		}
	}
}

// Plex clients group server-picker entries by the GUID on the wire. Search
// can rank different rating keys for the same movie, so compare identities
// after rendering has applied the cached Plex GUIDs.
func uniqueSearchMovies[T any](rows []T, seen map[string]bool, metadata func(*T) *model.Metadata) []T {
	n := 0
	positions := make(map[string]int)
	for i := range rows {
		md := metadata(&rows[i])
		if md != nil && md.Type == "movie" && md.GUID != "" {
			if pos, exists := positions[md.GUID]; exists {
				first := metadata(&rows[pos])
				if len(first.Media) == 0 && len(md.Media) > 0 {
					// Keep the original match position and score while using
					// the complete metadata and key of the copy with media.
					score := first.Score
					*first = *md
					first.Score = score
				}
				continue
			}
			if seen[md.GUID] {
				continue
			}
			seen[md.GUID] = true
			positions[md.GUID] = n
		}
		if n != i {
			rows[n] = rows[i]
		}
		n++
	}
	clear(rows[n:])
	return rows[:n]
}

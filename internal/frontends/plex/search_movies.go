package plex

import (
	"strings"

	"github.com/braedonsaunders/ether/internal/frontend"
	"github.com/braedonsaunders/ether/internal/frontends/plex/model"
)

func uniqueHubSearchMovies(hubs []model.Hub) {
	seen := make(map[string]*model.Metadata)
	filter := func(hub *model.Hub) {
		before := len(hub.Metadata)
		hub.Metadata = uniqueSearchMovies(hub.Metadata, seen, func(row *model.Metadata) *model.Metadata { return row })
		removed := before - len(hub.Metadata)
		hub.Size -= removed
		if removed > 0 && hub.TotalSize != nil {
			hub.TotalSize = model.Ptr(*hub.TotalSize - removed)
		}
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
func uniqueSearchMovies[T any](rows []T, seen map[string]*model.Metadata, metadata func(*T) *model.Metadata) []T {
	n := 0
	for i := range rows {
		md := metadata(&rows[i])
		libraryMovie := md != nil && md.Type == "movie" && md.GUID != "" && strings.HasPrefix(md.Key, "/library/metadata/")
		if libraryMovie {
			if first := seen[md.GUID]; first != nil {
				if preferSearchMovie(md, first) {
					// Keep the original match position and score while
					// using the preferred copy's metadata and key.
					score := first.Score
					*first = *md
					first.Score = score
				}
				continue
			}
		}
		if n != i {
			rows[n] = rows[i]
		}
		if libraryMovie {
			seen[md.GUID] = metadata(&rows[n])
		}
		n++
	}
	clear(rows[n:])
	return rows[:n]
}

func preferSearchMovie(candidate, current *model.Metadata) bool {
	candidatePacked := isPackedSearchMovie(candidate.RatingKey)
	currentPacked := isPackedSearchMovie(current.RatingKey)
	if candidatePacked != currentPacked {
		return candidatePacked
	}
	return len(current.Media) == 0 && len(candidate.Media) > 0
}

func isPackedSearchMovie(ratingKey string) bool {
	key, err := frontend.ParseRatingKey(ratingKey)
	return err == nil && key.Kind() == frontend.KindMovie && key.TMDB() > 0
}

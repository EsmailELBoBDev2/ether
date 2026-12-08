package plex

import (
	"strings"

	"github.com/braedonsaunders/ether/internal/frontends/plex/model"
)

// mergeLibraryPieces joins the library pieces of a combined page row back
// into one row. A scoped Home narrows a combined row to each pinned
// library's titles (Trending in Movies, Trending in Shows); once the whole
// Home is answered together those pieces would sit apart as separate rows.
// The first piece keeps its place and takes the others' titles, alternating
// library by library; the later pieces are dropped. layoutIDs maps each
// scoped row id to the producer id the pieces share. One-row-per-library
// rows, cross-library rows and collection rows are left alone.
func mergeLibraryPieces(rows []model.Hub, layoutIDs map[string]string) []model.Hub {
	first := map[string]int{}
	pieces := map[int][]model.Hub{}
	out := make([]model.Hub, 0, len(rows))
	for _, row := range rows {
		producer := mergeableProducer(row, layoutIDs)
		if producer == "" {
			out = append(out, row)
			continue
		}
		if at, ok := first[producer]; ok && out[at].HubIdentifier != row.HubIdentifier {
			pieces[at] = append(pieces[at], row)
			continue
		}
		first[producer] = len(out)
		out = append(out, row)
	}
	for at, more := range pieces {
		out[at] = interleaveHubs(append([]model.Hub{out[at]}, more...))
	}
	return out
}

// mergeableProducer is the producer id shared by a combined row's library
// pieces, or "" for a row that is not one.
func mergeableProducer(row model.Hub, layoutIDs map[string]string) string {
	if row.Library != 0 || len(row.Directory) > 0 || len(row.Metadata) == 0 ||
		row.Type == "collection" || isCrossLibraryHub(row.HubIdentifier) {
		return ""
	}
	producer := layoutIDs[row.HubIdentifier]
	if producer == "" || producer == row.HubIdentifier {
		// Not a library projection (no @library scope was added).
		return ""
	}
	return producer
}

// interleaveHubs takes one title from each piece in turn. The merged row
// lists exactly its titles: it has no further pages to load.
func interleaveHubs(hubs []model.Hub) model.Hub {
	h := hubs[0]
	total := 0
	for _, piece := range hubs {
		total += len(piece.Metadata)
	}
	items := make([]model.Metadata, 0, total)
	seen := make(map[string]bool, total)
	keys := make([]string, 0, total)
	mixed := false
	for i := 0; len(items) < total; i++ {
		added := false
		for _, piece := range hubs {
			if i >= len(piece.Metadata) {
				continue
			}
			added = true
			m := piece.Metadata[i]
			if m.RatingKey != "" {
				if seen[m.RatingKey] {
					total--
					continue
				}
				seen[m.RatingKey] = true
				keys = append(keys, m.RatingKey)
			}
			if piece.Type != h.Type {
				mixed = true
			}
			items = append(items, m)
		}
		if !added {
			break
		}
	}
	if mixed {
		h.Type = "mixed"
	}
	h.Metadata = items
	h.Size = len(items)
	h.TotalSize = model.Ptr(len(items))
	h.More = false
	if len(keys) > 0 {
		_, query, hasQuery := strings.Cut(h.HubKey, "?")
		h.HubKey = "/library/metadata/" + strings.Join(keys, ",")
		if hasQuery {
			h.HubKey += "?" + query
		}
		h.Key = h.HubKey
	}
	return h
}

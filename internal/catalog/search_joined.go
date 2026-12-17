package catalog

import (
	"context"
	"regexp"
	"slices"
	"strings"

	"github.com/braedonsaunders/ether/internal/core"
)

var joinedTitleSeparator = regexp.MustCompile(`(?i)[&+,/]|\s+and\s+`)

// joinedRootTitles checks the same local and discovery indexes as ordinary
// search. It returns the candidate keys together so policy and detail reads
// can use one batch across all the component titles.
func (c *Catalog) joinedRootTitles(ctx context.Context, query string, wantMovie, wantTV, skipRelease, unfiltered bool, limit int) ([]core.RatingKey, map[core.RatingKey]float64, []core.Title, [][]core.RatingKey) {
	separators := joinedTitleSeparator.FindAllStringIndex(query, 5)
	if len(separators) == 0 || len(separators) >= 5 {
		return nil, nil, nil, nil
	}
	type matches struct {
		keys []core.RatingKey
		tail []core.Title
	}
	cache := make(map[string]matches)
	probe := func(text string) matches {
		if found, ok := cache[text]; ok {
			return found
		}
		var found matches
		if text != "" && ctx.Err() == nil {
			sq := parseSearchQuery(text)
			keys, scores, names := c.searchKeys(sq, wantMovie, wantTV, limit, false)
			for _, key := range keys {
				if names[key] != "" || scores[key] >= 0.96 {
					found.keys = append(found.keys, key)
				}
			}
			exact := ExactTitleMatcher(text)
			hits, _ := c.searchTail(sq, wantMovie, wantTV, limit)
			for _, entry := range hits {
				t := entry.Title
				if !t.Adult && exact(t) && !c.inLibrary(t.Key) && (unfiltered || skipRelease || entry.DateUnknown || t.IsReleased(c.now())) {
					t.SearchScore = 1
					found.tail = append(found.tail, t)
				}
			}
		}
		cache[text] = found
		return found
	}
	whole := probe(query)
	if len(whole.keys)+len(whole.tail) > 0 {
		return nil, nil, nil, nil
	}
	// Longer components are tried first so punctuation inside a title can
	// survive, for example the comma in "Paris, Texas & Seeds".
	var split func(int, int) ([]matches, bool)
	split = func(start, next int) ([]matches, bool) {
		if start > 0 {
			if found := probe(strings.TrimSpace(query[start:])); len(found.keys)+len(found.tail) > 0 {
				return []matches{found}, true
			}
		}
		for i := len(separators) - 1; i >= next; i-- {
			found := probe(strings.TrimSpace(query[start:separators[i][0]]))
			if len(found.keys)+len(found.tail) == 0 {
				continue
			}
			if rest, ok := split(separators[i][1], i+1); ok {
				return append([]matches{found}, rest...), true
			}
		}
		return nil, false
	}
	parts, ok := split(0, 0)
	if !ok {
		return nil, nil, nil, nil
	}
	var keys []core.RatingKey
	var tail []core.Title
	var groups [][]core.RatingKey
	scores := make(map[core.RatingKey]float64)
	for _, part := range parts {
		group := slices.Clone(part.keys)
		for _, t := range part.tail {
			group = append(group, t.Key)
		}
		groups = append(groups, group)
		for _, key := range part.keys {
			if _, exists := scores[key]; !exists {
				keys = append(keys, key)
				scores[key] = 1
			}
		}
		tail = append(tail, part.tail...)
	}
	return keys, scores, tail, groups
}

func hasEveryJoinedTitle(items []core.Title, groups [][]core.RatingKey) bool {
	for _, keys := range groups {
		if !slices.ContainsFunc(items, func(t core.Title) bool { return slices.Contains(keys, t.Key) }) {
			return false
		}
	}
	return true
}

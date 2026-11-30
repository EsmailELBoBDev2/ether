package catalog

import (
	"context"
	"strings"
	"unicode/utf8"

	"github.com/braedonsaunders/ether/internal/core"
)

const (
	// Two 256-key heads for each of at most 3,500 phrases fit in 14 MiB.
	shortChildHeadSize = 256
	shortChildPhrases  = 3500
)

type shortChildMatches struct {
	seasons  []core.RatingKey
	episodes []core.RatingKey
}

type shortChildIndex map[string]*shortChildMatches

func (ix shortChildIndex) candidates(query string, seasons, episodes bool) ([]core.RatingKey, bool) {
	if ix == nil || utf8.RuneCountInString(query) > 2 {
		return nil, false
	}
	if head := ix[strings.ToLower(query)]; head != nil {
		if !seasons {
			return head.episodes, true
		}
		if !episodes {
			return head.seasons, true
		}
		out := make([]core.RatingKey, 0, len(head.seasons)+len(head.episodes))
		out = append(out, head.seasons...)
		out = append(out, head.episodes...)
		return out, true
	}
	return nil, true
}

func (ix shortChildIndex) add(phrase string, season bool, key core.RatingKey) {
	head := ix[phrase]
	if head == nil {
		if len(ix) >= shortChildPhrases {
			return
		}
		head = &shortChildMatches{}
		ix[strings.Clone(phrase)] = head
	}
	keys := &head.episodes
	if season {
		keys = &head.seasons
	}
	if n := len(*keys); n < shortChildHeadSize && (n == 0 || (*keys)[n-1] != key) {
		*keys = append(*keys, key)
	}
}

func (ix shortChildIndex) addName(name string, season bool, key core.RatingKey) {
	name = strings.ToLower(name)
	for i := range name {
		_, width := utf8.DecodeRuneInString(name[i:])
		end := i + width
		ix.add(name[i:end], season, key)
		if end < len(name) {
			_, width := utf8.DecodeRuneInString(name[end:])
			ix.add(name[i:end+width], season, key)
		}
	}
}

// loadShortChildIndex ranks the literal season and episode substrings at
// snapshot build time. Serving search only reads the selected key heads.
func (c *Catalog) loadShortChildIndex(ctx context.Context) (shortChildIndex, error) {
	rows, err := c.db.QueryContext(ctx, `
		SELECT t.key, t.type, t.title, t.original_title, COALESCE(a.title, '')
		FROM catalog_titles t LEFT JOIN catalog_alt_titles a ON a.key=t.key
		WHERE t.type IN ('season','episode') AND t.adult=0
		ORDER BY t.popularity DESC, t.key`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ix := make(shortChildIndex)
	for rows.Next() {
		var key core.RatingKey
		var typ, title, original, alias string
		if err := rows.Scan(&key, &typ, &title, &original, &alias); err != nil {
			return nil, err
		}
		season := typ == string(core.TypeSeason)
		ix.addName(title, season, key)
		if original != title {
			ix.addName(original, season, key)
		}
		if alias != title && alias != original {
			ix.addName(alias, season, key)
		}
	}
	return ix, rows.Err()
}

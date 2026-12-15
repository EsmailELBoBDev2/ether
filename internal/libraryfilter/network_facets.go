package libraryfilter

import (
	"slices"
	"strings"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
)

// NetworkFacetSeek identifies an indexed superset of a rule's matches.
// The caller must still apply the complete first-match policy.
type NetworkFacetSeek struct {
	Where     string
	Args      []any
	Genre     bool
	Year      bool
	Keywords  []string
	Score     string
	ScoreArgs []any
}

// NetworkFacetSeeks covers every way a show can be allowed by a
// default-hide policy. A nil result means at least one allow path has no
// supported index condition. An empty result means the policy shows no shows.
func (f *Filter) NetworkFacetSeeks() []NetworkFacetSeek {
	if f == nil || f.FallbackForType(core.TypeShow) != "hide" {
		return nil
	}
	seeks := make([]NetworkFacetSeek, 0, len(f.rules))
	for _, rule := range f.rules {
		if rule.action != "show" || (rule.typ != "show" && rule.typ != "mixed") {
			continue
		}
		if rule.match == "any" {
			for _, condition := range rule.rules {
				seek, ok := condition.networkFacet(f.dialect)
				if !ok {
					return nil
				}
				seeks = append(seeks, seek)
			}
			continue
		}
		var all NetworkFacetSeek
		var parts []string
		for _, condition := range rule.rules {
			seek, ok := condition.networkFacet(f.dialect)
			// Two genre terms may be fulfilled by two separate genre rows
			// on one title. Only one is safe to push down onto a single row.
			if !ok || (all.Genre && seek.Genre) {
				continue
			}
			parts = append(parts, "("+seek.Where+")")
			all.Args = append(all.Args, seek.Args...)
			all.Genre = all.Genre || seek.Genre
			all.Year = all.Year || seek.Year
			if len(all.Keywords) == 0 {
				all.Keywords = seek.Keywords
			}
			if all.Score == "" {
				all.Score, all.ScoreArgs = seek.Score, seek.ScoreArgs
			}
		}
		if len(parts) == 0 {
			return nil
		}
		all.Where = strings.Join(parts, " AND ")
		seeks = append(seeks, all)
	}
	return seeks
}

func (c condition) networkFacet(dialect store.Dialect) (NetworkFacetSeek, bool) {
	switch c.field {
	case "genre":
		switch c.op {
		case "known":
			return NetworkFacetSeek{Where: "f.genre<>''", Genre: true}, true
		case "is", "in":
			args := make([]any, len(c.values))
			for i, name := range c.values {
				args[i] = name
			}
			column := "f.genre"
			if dialect == store.SQLite && slices.ContainsFunc(c.values, func(value string) bool { return !store.IsASCII(value) }) {
				column = "unicode_lower(f.genre)"
			}
			return NetworkFacetSeek{Where: column + " IN (" + store.Placeholders(len(args)) + ")", Args: args, Genre: true}, true
		}
	case "keyword":
		if c.op == "is" || c.op == "in" {
			return NetworkFacetSeek{Where: "1=1", Keywords: c.values}, true
		}
	case "rating":
		switch c.op {
		case "is", "gte", "lte", "between", "known":
			where, args := c.sql(dialect)
			return NetworkFacetSeek{Where: "1=1", Score: strings.ReplaceAll(where, "t.rating", "r.rating"), ScoreArgs: args}, true
		}
	case "year", "contentRating":
		where, args := c.sql(dialect)
		where = strings.ReplaceAll(where, "t.content_rating_rank", "f.rating_rank")
		where = strings.ReplaceAll(where, "t.year", "f.year")
		return NetworkFacetSeek{Where: where, Args: args, Year: c.field == "year"}, true
	}
	return NetworkFacetSeek{}, false
}

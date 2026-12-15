package catalog

import (
	"slices"
	"strings"

	"github.com/braedonsaunders/ether/internal/libraryfilter"
	"github.com/braedonsaunders/ether/internal/store"
)

// Look up exact intersections before evaluating any per-title policy. The
// saved projection also lets a keyword plus a score threshold seek one range.
func (p networkReadPlan) keywordCandidates(alias, name string, seek libraryfilter.NetworkFacetSeek) (string, []any) {
	dims, dimsArgs := p.dims("b", alias, name)
	if p.browsable {
		dims += " AND b.eligible=1"
	}
	var values []string
	var args []any
	seen := make(map[string]bool, len(seek.Keywords))
	for _, word := range seek.Keywords {
		if !seen[word] {
			seen[word] = true
			values = append(values, "(CAST(? AS TEXT))")
			args = append(args, word)
		}
	}
	const scope = "w.keyword,b.scope,b.studio,b.eligible,b.rating_rank"
	query := "WITH words(keyword) AS (VALUES " + strings.Join(values, ",") + ")," +
		" present AS MATERIALIZED (SELECT w.keyword FROM words w WHERE EXISTS" +
		" (SELECT 1 FROM network_index_keyword_links k WHERE k.keyword=w.keyword LIMIT 1 OFFSET 0))"
	saved := "EXISTS (SELECT 1 FROM network_index_keywords k WHERE k.keyword=w.keyword)"
	useSavedScore := seek.Score != "" && !seek.Genre && !seek.Year
	query += ", buckets AS MATERIALIZED (SELECT " + scope +
		" FROM present w CROSS JOIN network_index_counts b WHERE " + dims + " AND b.titles>0"
	args = append(args, dimsArgs...)
	if useSavedScore {
		query += " AND NOT (" + saved + ")"
	}
	if seek.GenreWhere != "" {
		query += " AND CASE WHEN " + saved + " THEN EXISTS (SELECT 1 FROM network_index_keyword_genre_counts g" +
			" WHERE g.keyword=w.keyword AND g.scope=b.scope AND g.studio=b.studio AND g.eligible=b.eligible" +
			" AND g.rating_rank=b.rating_rank AND (" + strings.ReplaceAll(seek.GenreWhere, "f.genre", "g.genre") +
			") AND g.titles>0 LIMIT 1 OFFSET 0) ELSE TRUE END"
		args = append(args, seek.GenreArgs...)
	}
	query += ")"
	plain, plainArgs := p.keywordBucketLinks("buckets", "network_index_keyword_links", "", libraryfilter.NetworkFacetSeek{})
	if seek.Genre || seek.Year || seek.Score != "" {
		plain, plainArgs = p.keywordFacetIntersection(seek)
	}
	if !useSavedScore {
		return query + " " + plain, append(args, plainArgs...)
	}
	query += ", scored AS MATERIALIZED (SELECT " + scope +
		" FROM present w CROSS JOIN network_index_keyword_counts b WHERE b.keyword=w.keyword AND " + dims + " AND b.titles>0 AND " + saved + ")"
	args = append(args, dimsArgs...)
	score, scoreArgs := p.keywordBucketLinks("scored", "network_index_keyword_members", "network_index_keyword_score", seek)
	return query + " " + plain + " UNION ALL " + score, append(append(args, plainArgs...), scoreArgs...)
}

// For a compound selector, compare small indexed prefixes without counting a
// dense bucket. A completed prefix gives the exact size of its side. When
// both hit the sample size, start with the structured facet. The selected
// join is unrestricted and the caller still applies the entire viewer policy.
func (p networkReadPlan) keywordFacetIntersection(seek libraryfilter.NetworkFacetSeek) (string, []any) {
	const sample = "32"
	const keywordTable = "network_index_keyword_links k"
	const members = "network_index_members m"
	keywordMatch := "k.keyword=b.keyword AND " + strings.ReplaceAll(networkBucketMatch, "m.", "k.")
	memberMatch := networkBucketMatch
	var releaseArgs []any
	if p.browsable && !p.ignoreRelease {
		keywordMatch += " AND k.released_ts<=?"
		memberMatch += " AND m.released_ts<=?"
		releaseArgs = append(releaseArgs, p.now)
	}

	var point string
	var pointArgs []any
	facetFrom, facetMatch := members, memberMatch
	facetArgs := slices.Clone(releaseArgs)
	if seek.Score != "" {
		score := strings.ReplaceAll(seek.Score, "r.rating", "m.score")
		facetFrom += p.indexedBy("network_index_score")
		facetMatch += " AND (" + score + ")"
		facetArgs = append(facetArgs, seek.ScoreArgs...)
		point = " AND EXISTS (SELECT 1 FROM " + members + " WHERE m.key=k.key AND " + networkBucketMatch +
			" AND (" + score + ") LIMIT 1 OFFSET 0)"
		pointArgs = append(pointArgs, seek.ScoreArgs...)
	}
	if seek.Genre || seek.Year {
		const facetTable = "network_index_facets f"
		facetCondition := "f.scope=b.scope AND f.studio=b.studio AND f.rating_rank=b.rating_rank AND (" + seek.Where + ")"
		if !seek.Genre {
			facetCondition += " AND f.genre=''"
		}
		point += " AND EXISTS (SELECT 1 FROM " + facetTable + " WHERE f.key=k.key AND " + facetCondition + " LIMIT 1 OFFSET 0)"
		pointArgs = append(pointArgs, seek.Args...)
		if seek.Score == "" {
			index := "network_index_facets_rating"
			if seek.Year {
				index = "network_index_facets_year"
			}
			facetFrom = facetTable + p.indexedBy(index) + " CROSS JOIN " + members
			facetMatch += " AND m.key=f.key AND " + facetCondition
		} else {
			facetMatch += " AND EXISTS (SELECT 1 FROM " + facetTable + " WHERE f.key=m.key AND " + facetCondition + " LIMIT 1 OFFSET 0)"
		}
		facetArgs = append(facetArgs, seek.Args...)
	}

	query := "WITH keyword_sizes AS MATERIALIZED (SELECT b.*, (SELECT COUNT(*) FROM (SELECT 1 FROM " + keywordTable +
		" WHERE " + keywordMatch + " LIMIT " + sample + ") k) AS keyword_size FROM buckets b)," +
		" facet_sizes AS MATERIALIZED (SELECT b.*, (SELECT COUNT(*) FROM (SELECT 1 FROM " + facetFrom +
		" WHERE " + facetMatch + " LIMIT " + sample + ") f) AS facet_size FROM keyword_sizes b WHERE b.keyword_size>0)," +
		" by_keyword AS MATERIALIZED (SELECT * FROM facet_sizes WHERE keyword_size<facet_size)," +
		" by_facet AS MATERIALIZED (SELECT * FROM facet_sizes WHERE facet_size>0 AND facet_size<=keyword_size) "
	fromKeyword := keywordTable + " WHERE " + keywordMatch + point
	// A facet candidate supplies the exact release date as well as the key.
	// Together with the bucket and term, that is the link table's primary key.
	fromFacet := facetFrom + " WHERE " + facetMatch + " AND EXISTS (SELECT 1 FROM " +
		keywordTable + " WHERE k.keyword=b.keyword AND k.scope=b.scope AND k.studio=b.studio AND k.eligible=b.eligible" +
		" AND k.rating_rank=b.rating_rank AND k.released_ts=m.released_ts AND k.key=m.key LIMIT 1 OFFSET 0)"
	if p.dialect == store.Postgres {
		query += "SELECT k.key FROM by_keyword b CROSS JOIN LATERAL (SELECT k.key FROM " + fromKeyword + " OFFSET 0) k" +
			" UNION ALL SELECT f.key FROM by_facet b CROSS JOIN LATERAL (SELECT m.key FROM " + fromFacet + " OFFSET 0) f"
	} else {
		// CROSS JOIN fixes each SQLite driver without pinning the keyed
		// membership probes to a facet-range index.
		query += "SELECT k.key FROM by_keyword b CROSS JOIN " + fromKeyword +
			" UNION ALL SELECT m.key FROM by_facet b CROSS JOIN " + fromFacet
	}
	args := append(slices.Clone(releaseArgs), facetArgs...)
	args = append(append(append(args, releaseArgs...), pointArgs...), facetArgs...)
	return "SELECT q.key FROM (" + query + ") q", args
}

func (p networkReadPlan) keywordBucketLinks(buckets, table, index string, seek libraryfilter.NetworkFacetSeek) (string, []any) {
	match := networkBucketMatch + " AND m.keyword=b.keyword"
	var args []any
	if p.browsable && !p.ignoreRelease {
		match += " AND m.released_ts<=?"
		args = append(args, p.now)
	}
	if seek.Score != "" {
		match += " AND (" + strings.ReplaceAll(seek.Score, "r.rating", "m.score") + ")"
		args = append(args, seek.ScoreArgs...)
	}
	if p.dialect == store.Postgres {
		order := ""
		if seek.Score != "" {
			order = " ORDER BY m.score,m.released_ts,m.key"
		}
		return "SELECT m.key FROM " + buckets + " b CROSS JOIN LATERAL (SELECT m.key FROM " + table +
			" m WHERE " + match + order + " OFFSET 0) m", args
	}
	return "SELECT m.key FROM " + buckets + " b CROSS JOIN " + table + " m" + p.indexedBy(index) + " WHERE " + match, args
}

func (p networkReadPlan) scoreCandidates(alias, name string, seek libraryfilter.NetworkFacetSeek) (string, []any) {
	return p.valueCandidates(alias, name, "network_index_members", "network_index_score",
		strings.ReplaceAll(seek.Score, "r.rating", "m.score"), seek.ScoreArgs)
}

func (p networkReadPlan) factCandidates(alias, name string, seek libraryfilter.NetworkFacetSeek) (string, []any) {
	index := ""
	if seek.FactText {
		index = "network_index_rule_facts_text"
	}
	return p.valueCandidates(alias, name, "network_index_rule_facts", index, "m.field=? AND ("+seek.FactWhere+")",
		append([]any{seek.FactField}, seek.FactArgs...))
}

func (p networkReadPlan) valueCandidates(alias, name, table, index, where string, values []any) (string, []any) {
	dims, args := p.dims("b", alias, name)
	if p.browsable {
		dims += " AND b.eligible=1"
	}
	dims += " AND b.titles>0"
	match := networkBucketMatch + " AND (" + where + ")"
	if p.dialect == store.Postgres {
		return "SELECT m.key FROM network_index_counts b CROSS JOIN LATERAL (SELECT m.key FROM " + table + " m WHERE " +
			match + " OFFSET 0) m WHERE " + dims, append(append([]any{}, values...), args...)
	}
	return "SELECT m.key FROM network_index_counts b CROSS JOIN " + table + " m" + p.indexedBy(index) +
		" WHERE " + dims + " AND " + match, append(args, values...)
}

package catalog

import (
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
	query += ", buckets AS MATERIALIZED (SELECT " + scope +
		" FROM present w CROSS JOIN network_index_counts b WHERE " + dims + " AND b.titles>0"
	args = append(args, dimsArgs...)
	if seek.Score != "" {
		query += " AND NOT (" + saved + ")"
	}
	query += ")"
	plain, plainArgs := p.keywordBucketLinks("buckets", "network_index_keyword_links", "", libraryfilter.NetworkFacetSeek{})
	if seek.Score == "" {
		return query + " " + plain, append(args, plainArgs...)
	}
	query += ", scored AS MATERIALIZED (SELECT " + scope +
		" FROM present w CROSS JOIN network_index_keyword_counts b WHERE b.keyword=w.keyword AND " + dims + " AND b.titles>0 AND " + saved + ")"
	args = append(args, dimsArgs...)
	score, scoreArgs := p.keywordBucketLinks("scored", "network_index_keyword_members", "network_index_keyword_score", seek)
	return query + " " + plain + " UNION ALL " + score, append(append(args, plainArgs...), scoreArgs...)
}

func (p networkReadPlan) keywordBucketLinks(buckets, table, index string, seek libraryfilter.NetworkFacetSeek) (string, []any) {
	match := networkBucketMatch + " AND m.keyword=b.keyword"
	var args []any
	if p.browsable {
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

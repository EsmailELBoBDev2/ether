package catalog

import (
	"strings"

	"github.com/braedonsaunders/ether/internal/libraryfilter"
	"github.com/braedonsaunders/ether/internal/store"
)

// Saved terms use their exact count buckets. Draft terms use the network's
// existing buckets and seek the same ordered links by term and bucket.
func (p networkReadPlan) keywordCandidates(alias, name string, keywords []string) (string, []any) {
	dims, dimsArgs := p.dims("b", alias, name)
	if p.browsable {
		dims += " AND b.eligible=1"
	}
	var terms []string
	var args []any
	seen := make(map[string]bool, len(keywords))
	for _, word := range keywords {
		if !seen[word] {
			seen[word] = true
			terms = append(terms, "(CAST(? AS TEXT))")
			args = append(args, word)
		}
	}
	const dimensions = "w.keyword,b.scope,b.studio,b.eligible,b.rating_rank"
	buckets := "WITH words(keyword) AS (VALUES " + strings.Join(terms, ",") + ")," +
		" buckets AS MATERIALIZED (SELECT " + dimensions +
		" FROM words w CROSS JOIN network_index_keyword_counts b WHERE w.keyword=b.keyword AND " + dims + " AND b.titles>0" +
		" UNION ALL SELECT " + dimensions + " FROM words w CROSS JOIN network_index_counts b WHERE " + dims +
		" AND b.titles>0 AND NOT EXISTS (SELECT 1 FROM network_index_keywords k WHERE k.keyword=w.keyword))"
	args = append(append(args, dimsArgs...), dimsArgs...)
	match := networkBucketMatch + " AND m.keyword=b.keyword"
	if p.browsable {
		match += " AND m.released_ts<=?"
		args = append(args, p.now)
	}
	if p.dialect == store.Postgres {
		return buckets + " SELECT m.key FROM buckets b CROSS JOIN LATERAL (SELECT m.key" +
			" FROM network_index_keyword_members m WHERE " + match + " OFFSET 0) m", args
	}
	return buckets + " SELECT m.key FROM buckets b CROSS JOIN network_index_keyword_members m WHERE " + match, args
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

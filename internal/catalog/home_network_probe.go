package catalog

import (
	"strings"

	"github.com/braedonsaunders/ether/internal/libraryfilter"
	"github.com/braedonsaunders/ether/internal/store"
)

// Saved terms use their exact count buckets. Draft terms seek the ordered
// catalogue associations and network memberships, skipping gaps in either
// index. Each iteration advances the lower cursor to the other cursor.
func (p networkReadPlan) keywordCandidates(alias, name string, keywords []string) (string, []any) {
	dims, dimsArgs := p.dims("b", alias, name)
	if p.browsable {
		dims += " AND b.eligible=1"
	}
	var terms []string
	var args []any
	seen := make(map[string]bool, len(keywords))
	for _, word := range keywords {
		if seen[word] {
			continue
		}
		seen[word] = true
		terms = append(terms, "(CAST(? AS TEXT),CAST(? AS INTEGER))")
		mode := 0
		if p.dialect == store.SQLite && !store.IsASCII(word) {
			mode = 1
		}
		args = append(args, word, mode)
	}
	const dimensions = "keyword,scope,studio,eligible,rating_rank"
	const wordBucket = "w.keyword,b.scope,b.studio,b.eligible,b.rating_rank"
	const bucketMatch = "m.scope=b.scope AND m.studio=b.studio AND m.eligible=b.eligible AND m.rating_rank=b.rating_rank"
	savedMatch := bucketMatch + " AND m.keyword=b.keyword"
	draftMatch := bucketMatch
	draftDue, releaseColumn := "", "CAST(NULL AS BIGINT)"
	if p.browsable {
		releaseColumn = "CAST(? AS BIGINT)"
		draftMatch += " AND m.released_ts<=b.due"
		savedMatch += " AND m.released_ts<=?"
		draftDue = " AND EXISTS (SELECT 1 FROM network_index_members m WHERE " + bucketMatch + " AND m.released_ts<=?)"
	}
	query := "WITH RECURSIVE words(keyword,folded) AS (VALUES " + strings.Join(terms, ",") + ")," +
		" saved AS MATERIALIZED (SELECT " + wordBucket +
		" FROM words w CROSS JOIN network_index_keyword_counts b WHERE b.keyword=w.keyword AND " + dims + " AND b.titles>0)," +
		" draft_words AS (SELECT w.keyword,w.folded AS mode FROM words w WHERE NOT EXISTS" +
		" (SELECT 1 FROM network_index_keywords k WHERE k.keyword=w.keyword)"
	args = append(args, dimsArgs...)
	if p.dialect == store.SQLite {
		// Old SQLite writers can leave a Unicode shadow value unset.
		// Seek that partial index separately so neither branch needs an
		// OR or a sort to get the next title key.
		query += " UNION ALL SELECT w.keyword,2 AS mode FROM words w WHERE w.folded=1 AND NOT EXISTS" +
			" (SELECT 1 FROM network_index_keywords k WHERE k.keyword=w.keyword)"
	}
	query += "), draft AS MATERIALIZED (SELECT " + wordBucket + ",w.mode," + releaseColumn + " AS due" +
		" FROM draft_words w CROSS JOIN network_index_counts b WHERE " + dims + " AND b.titles>0" + draftDue + ")"
	if p.browsable {
		args = append(args, p.now)
	}
	args = append(args, dimsArgs...)
	if p.browsable {
		args = append(args, p.now)
	}
	networkKey := func(bound string) string {
		return "(SELECT m.key FROM network_index_members m" + p.indexedBy("network_index_bucket_key") +
			" WHERE " + draftMatch + bound + " ORDER BY m.key LIMIT 1)"
	}
	query += ", pairs(" + dimensions + ",mode,due,network_key,keyword_key) AS (" +
		" SELECT b.*, " + networkKey("") + "," + p.nextDraftKeywordKey(false) + " FROM draft b" +
		" UNION ALL SELECT " + dimensions + ",b.mode,b.due," +
		" CASE WHEN b.network_key<b.keyword_key THEN " + networkKey(" AND m.key>=b.keyword_key") + " ELSE b.network_key END," +
		" CASE WHEN b.keyword_key<=b.network_key THEN " + p.nextDraftKeywordKey(true) +
		" ELSE b.keyword_key END FROM pairs b WHERE b.network_key IS NOT NULL AND b.keyword_key IS NOT NULL)"
	saved := "SELECT m.key FROM saved b CROSS JOIN network_index_keyword_members m WHERE " + savedMatch
	if p.dialect == store.Postgres {
		saved = "SELECT m.key FROM saved b CROSS JOIN LATERAL (SELECT m.key FROM network_index_keyword_members m WHERE " +
			savedMatch + " OFFSET 0) m"
	}
	if p.browsable {
		args = append(args, p.now)
	}
	return query + " " + saved + " UNION ALL SELECT keyword_key FROM pairs WHERE keyword_key=network_key", args
}

func (p networkReadPlan) nextDraftKeywordKey(advance bool) string {
	if p.dialect == store.Postgres {
		// Keep the expression-index order through LIMIT. PostgreSQL can
		// otherwise satisfy ORDER BY key from the primary key and filter
		// unrelated keywords while walking it. A different term at the
		// lower bound proves the requested term's range is exhausted.
		const term = "LOWER(k.keyword)"
		const pair = "(" + term + ",k.key)"
		bound := term + ">=b.keyword"
		if advance {
			bound = pair + ">=(b.keyword,b.network_key) AND " + pair + ">(b.keyword,b.keyword_key)"
		}
		return "(SELECT n.key FROM (SELECT " + term + " AS keyword,k.key FROM catalog_keywords k WHERE " + bound +
			" ORDER BY " + term + ",k.key LIMIT 1) n WHERE n.keyword=b.keyword)"
	}
	bound := ""
	if advance {
		bound = " AND k.key>=b.network_key AND k.key>b.keyword_key"
	}
	seek := func(index, match string) string {
		return "(SELECT k.key FROM catalog_keywords k" + p.indexedBy(index) + " WHERE " +
			match + bound + " ORDER BY k.key LIMIT 1)"
	}
	plain := seek("catalog_keywords_console_lower", "LOWER(k.keyword)=b.keyword")
	// The partial Unicode indexes are installed after startup. The
	// predicates can use them when present without requiring them to open.
	folded := seek("", "k.keyword_fold IS NOT NULL AND k.keyword_fold=b.keyword")
	raw := seek("", "k.keyword_fold IS NULL AND k.keyword GLOB '"+
		store.SQLiteNonASCIIGlob+"' AND unicode_lower(k.keyword)=b.keyword")
	return "CASE b.mode WHEN 0 THEN " + plain + " WHEN 1 THEN " + folded + " ELSE " + raw + " END"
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

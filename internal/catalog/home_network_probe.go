package catalog

import (
	"strings"

	"github.com/braedonsaunders/ether/internal/libraryfilter"
	"github.com/braedonsaunders/ether/internal/store"
)

// Saved terms use their exact count buckets. Draft terms seek the ordered
// catalogue associations and network memberships, skipping gaps in either
// index. Each iteration advances the lower cursor to the other cursor.
func (p networkReadPlan) keywordCandidates(alias, name string, seek libraryfilter.NetworkFacetSeek) (string, []any) {
	dims, dimsArgs := p.dims("b", alias, name)
	if p.browsable {
		dims += " AND b.eligible=1"
	}
	var terms []string
	var args []any
	const draftSeekLimit = "64"
	seen := make(map[string]bool, len(seek.Keywords))
	for _, word := range seek.Keywords {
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
	const bucketMatch = networkBucketMatch
	savedMatch := bucketMatch + " AND m.keyword=b.keyword"
	draftMatch := bucketMatch
	draftDue, releaseColumn := "", "CAST(NULL AS BIGINT)"
	if p.browsable {
		releaseColumn = "CAST(? AS BIGINT)"
		draftMatch += " AND m.released_ts<=b.due"
		savedMatch += " AND m.released_ts<=?"
		draftDue = " AND EXISTS (SELECT 1 FROM network_index_members m WHERE " + bucketMatch + " AND m.released_ts<=? LIMIT 1 OFFSET 0)"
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
	query += "), draft AS MATERIALIZED (SELECT " + wordBucket + ",w.mode," + releaseColumn + " AS due,b.titles" +
		" FROM draft_words w CROSS JOIN network_index_counts b WHERE " + dims + " AND b.titles>0" + draftDue
	if p.browsable {
		args = append(args, p.now)
	}
	args = append(args, dimsArgs...)
	if p.browsable {
		args = append(args, p.now)
	}
	// A pure facet miss can end before either draft cursor is opened.
	if seek.Score != "" {
		query += " AND EXISTS (SELECT 1 FROM network_index_members m" + p.indexedBy("network_index_score") +
			" WHERE " + bucketMatch + " AND (" + strings.ReplaceAll(seek.Score, "r.rating", "m.score") + ") LIMIT 1 OFFSET 0)"
		args = append(args, seek.ScoreArgs...)
	}
	if seek.Genre || seek.Year {
		match, values := p.draftFacetMatch(seek, "b")
		query += " AND " + match
		args = append(args, values...)
	}
	query += ")"
	networkKey := func(bound string) string {
		return "(SELECT m.key FROM network_index_members m" + p.indexedBy("network_index_bucket_key") +
			" WHERE " + draftMatch + bound + " ORDER BY m.key LIMIT 1)"
	}
	query += ", pairs(" + dimensions + ",mode,due,titles,network_key,keyword_key,steps) AS (" +
		" SELECT b.*, " + networkKey("") + "," + p.nextDraftKeywordKey(false) + ",0 FROM draft b" +
		" UNION ALL SELECT " + dimensions + ",b.mode,b.due,b.titles," +
		" CASE WHEN b.network_key<b.keyword_key THEN " + networkKey(" AND m.key>=b.keyword_key") + " ELSE b.network_key END," +
		" CASE WHEN b.keyword_key<=b.network_key THEN " + p.nextDraftKeywordKey(true) +
		" ELSE b.keyword_key END,b.steps+1 FROM pairs b WHERE b.network_key IS NOT NULL AND b.keyword_key IS NOT NULL AND b.steps<" + draftSeekLimit + ")"
	// Sample postings through the existing index. This identifies the
	// smaller side when either side fits the sample, without a full count
	// of a dense unsaved term or an all-keyword write-time projection.
	query += ", stopped AS (SELECT b.*,CASE WHEN b.network_key>b.keyword_key THEN b.network_key ELSE b.keyword_key END AS start_key" +
		" FROM pairs b WHERE steps=" + draftSeekLimit + " AND b.network_key IS NOT NULL AND b.keyword_key IS NOT NULL)," +
		" draft_plan AS MATERIALIZED (SELECT b.*," + p.draftPostingSample() + " AS keyword_sample FROM stopped b)"

	savedIndex := ""
	if seek.Score != "" {
		savedIndex = p.indexedBy("network_index_keyword_score")
		savedMatch += " AND (" + strings.ReplaceAll(seek.Score, "r.rating", "m.score") + ")"
	}
	saved := "SELECT m.key FROM saved b CROSS JOIN network_index_keyword_members m" + savedIndex + " WHERE " + savedMatch
	if p.dialect == store.Postgres {
		order := ""
		if seek.Score != "" {
			order = " ORDER BY m.score,m.released_ts,m.key"
		}
		saved = "SELECT m.key FROM saved b CROSS JOIN LATERAL (SELECT m.key FROM network_index_keyword_members m WHERE " +
			savedMatch + order + " OFFSET 0) m"
	}
	if p.browsable {
		args = append(args, p.now)
	}
	args = append(args, seek.ScoreArgs...)
	fallback, fallbackArgs := p.draftKeywordFallback(seek, draftMatch)
	return query + " " + saved + " UNION ALL SELECT keyword_key FROM pairs WHERE keyword_key=network_key" +
		" UNION ALL " + fallback, append(args, fallbackArgs...)
}

func (p networkReadPlan) draftFacetMatch(seek libraryfilter.NetworkFacetSeek, member string) (string, []any) {
	index := "network_index_facets_rating"
	if seek.Year {
		index = "network_index_facets_year"
	}
	match := "f.scope=" + member + ".scope AND f.studio=" + member + ".studio AND f.rating_rank=" + member + ".rating_rank"
	if member == "m" {
		match += " AND f.key=m.key"
		index = "" // A title probe can use the key-first primary key.
	}
	if !seek.Genre {
		match += " AND f.genre=''"
	}
	return "EXISTS (SELECT 1 FROM network_index_facets f" + p.indexedBy(index) +
		" WHERE " + match + " AND (" + seek.Where + ") LIMIT 1 OFFSET 0)", seek.Args
}

type draftPostingMode struct {
	index, match string
}

func (p networkReadPlan) draftPostingModes() []draftPostingMode {
	modes := []draftPostingMode{{"catalog_keywords_console_lower", "LOWER(k.keyword)=b.keyword"}}
	if p.dialect != store.SQLite {
		return modes
	}
	return append(modes,
		draftPostingMode{"", "k.keyword_fold IS NOT NULL AND k.keyword_fold=b.keyword"},
		draftPostingMode{"", "k.keyword_fold IS NULL AND k.keyword GLOB '" + store.SQLiteNonASCIIGlob +
			"' AND unicode_lower(k.keyword)=b.keyword"})
}

func (p networkReadPlan) draftPostingSample() string {
	var samples []string
	for _, mode := range p.draftPostingModes() {
		samples = append(samples, "(SELECT COUNT(*) FROM (SELECT 1 FROM catalog_keywords k"+p.indexedBy(mode.index)+
			" WHERE "+mode.match+" AND k.key>=b.start_key LIMIT 256) kw)")
	}
	if len(samples) == 1 {
		return samples[0]
	}
	return "CASE b.mode WHEN 0 THEN " + samples[0] + " WHEN 1 THEN " + samples[1] + " ELSE " + samples[2] + " END"
}

func (p networkReadPlan) draftKeywordFallback(seek libraryfilter.NetworkFacetSeek, match string) (string, []any) {
	var params []any
	if seek.Score != "" {
		match += " AND (" + strings.ReplaceAll(seek.Score, "r.rating", "m.score") + ")"
		params = append(params, seek.ScoreArgs...)
	}
	if seek.Genre || seek.Year {
		facet, args := p.draftFacetMatch(seek, "m")
		match += " AND " + facet
		params = append(params, args...)
	}
	modes := p.draftPostingModes()
	var branches, points []string
	var args []any
	for i, mode := range modes {
		condition := mode.match
		if len(modes) > 1 {
			condition = "b.mode=" + []string{"0", "1", "2"}[i] + " AND " + condition
		}
		points = append(points, "("+condition+")")
		member := "EXISTS (SELECT 1 FROM network_index_members m WHERE m.key=k.key AND " + match + " LIMIT 1 OFFSET 0)"
		postings := "SELECT k.key FROM catalog_keywords k" + p.indexedBy(mode.index) +
			" WHERE k.key>=b.start_key AND " + condition + " AND " + member
		if p.dialect == store.Postgres {
			branches = append(branches, "SELECT k.key FROM draft_plan b CROSS JOIN LATERAL ("+postings+
				" AND b.titles>b.keyword_sample OFFSET 0) k")
		} else {
			branches = append(branches, "SELECT k.key FROM draft_plan b CROSS JOIN catalog_keywords k"+p.indexedBy(mode.index)+
				" WHERE b.titles>b.keyword_sample AND k.key>=b.start_key AND "+condition+" AND "+member)
		}
		args = append(args, params...)
	}
	network := "SELECT m.key FROM network_index_members m" + p.indexedBy("network_index_bucket_key") +
		" WHERE m.key>=b.start_key AND " + match + " AND EXISTS (SELECT 1 FROM catalog_keywords k WHERE k.key=m.key AND (" +
		strings.Join(points, " OR ") + ") LIMIT 1 OFFSET 0)"
	if p.dialect == store.Postgres {
		branches = append(branches, "SELECT m.key FROM draft_plan b CROSS JOIN LATERAL ("+network+
			" AND b.titles<=b.keyword_sample OFFSET 0) m")
	} else {
		branches = append(branches, "SELECT m.key FROM draft_plan b CROSS JOIN network_index_members m"+p.indexedBy("network_index_bucket_key")+
			" WHERE b.titles<=b.keyword_sample AND m.key>=b.start_key AND "+match+
			" AND EXISTS (SELECT 1 FROM catalog_keywords k WHERE k.key=m.key AND ("+strings.Join(points, " OR ")+") LIMIT 1 OFFSET 0)")
	}
	return strings.Join(branches, " UNION ALL "), append(args, params...)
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

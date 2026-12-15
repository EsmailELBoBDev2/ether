package catalog

import (
	"context"
	"strings"

	"github.com/braedonsaunders/ether/internal/libraryfilter"
	"github.com/braedonsaunders/ether/internal/store"
)

const networkProbeBatch = 32

func (p networkReadPlan) presence(alias string, budget int) (string, []any) {
	if p.where == "" {
		if budget != networkProbeBatch {
			return "", nil
		}
		return p.bucketWitness(alias, "")
	}
	var branches []string
	var args []any
	exact := p
	exact.seeks = nil
	if p.seeks != nil {
		exact.seeks = make([]libraryfilter.NetworkFacetSeek, 0, len(p.seeks))
	}
	for _, seek := range p.seeks {
		driver, values := p.policyDriver(seek)
		if driver == "" {
			exact.seeks = append(exact.seeks, seek)
			continue
		}
		query, params := p.adaptivePresence(alias, seek, driver, values, budget)
		tracked, trackedArgs := trackedNetworkKeywords(seek.Keywords)
		if budget == networkProbeBatch {
			candidates, candidateArgs := p.keywordCandidates(alias, "", seek.Keywords)
			query = "SELECT CASE WHEN " + tracked + " THEN (SELECT m.key FROM (" + candidates + ") m" +
				" CROSS JOIN catalog_titles t WHERE t.key=m.key AND (" + p.where + ") LIMIT 1) ELSE (" + query + ") END"
			params = append(append(append(trackedArgs, candidateArgs...), p.params...), params...)
		} else {
			query = "SELECT CASE WHEN NOT (" + tracked + ") THEN (" + query + ") END"
			params = append(trackedArgs, params...)
		}
		branches = append(branches, "SELECT ("+query+") AS hit")
		args = append(args, params...)
	}
	if budget == networkProbeBatch && (exact.seeks == nil || len(exact.seeks) > 0) {
		from, dims, params := exact.policyMembers(alias, "", nil)
		branches = append(branches, "SELECT (SELECT m.key FROM "+from+" CROSS JOIN catalog_titles t WHERE "+
			dims+" AND t.key=m.key AND ("+p.where+") LIMIT 1) AS hit")
		args = append(args, params...)
		args = append(args, p.params...)
	}
	if len(branches) == 0 {
		return "", nil
	}
	return "SELECT MAX(hit) FROM (" + strings.Join(branches, " UNION ALL ") + ") matches", args
}

// The watched set distinguishes a known-empty intersection from an ad hoc
// keyword filter whose matching titles have never been materialized.
func trackedNetworkKeywords(keywords []string) (string, []any) {
	seen := make(map[string]bool, len(keywords))
	var args []any
	for _, word := range keywords {
		if !seen[word] {
			args = append(args, word)
			seen[word] = true
		}
	}
	return "(SELECT COUNT(*) FROM network_index_keywords WHERE keyword IN (" + placeholders(len(args)) + "))=?", append(args, len(args))
}

func (p networkReadPlan) keywordCandidates(alias, name string, keywords []string) (string, []any) {
	dims, args := p.dims("b", alias, name)
	if p.browsable {
		dims += " AND b.eligible=1"
	}
	dims += " AND b.keyword IN (" + placeholders(len(keywords)) + ") AND b.titles>0"
	for _, keyword := range keywords {
		args = append(args, keyword)
	}
	match := networkBucketMatch + " AND m.keyword=b.keyword"
	if p.dialect == store.Postgres {
		return "SELECT m.key FROM network_index_keyword_counts b CROSS JOIN LATERAL (SELECT m.key" +
			" FROM network_index_keyword_members m WHERE " + match + " OFFSET 0) m WHERE " + dims, args
	}
	return "SELECT m.key FROM network_index_keyword_counts b CROSS JOIN network_index_keyword_members m WHERE " + dims + " AND " + match, args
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

// adaptivePresence returns a visible key, NULL for an exhausted side, and
// -1 when both sets still have candidates. Doubling the prefix bounds the
// combined work by the smaller stream without pre-counting a dense range.
// The rollup witness runs first and prevents either probe if the network has
// no title in the viewer's library and rating buckets.
func (p networkReadPlan) adaptivePresence(alias string, seek libraryfilter.NetworkFacetSeek, driver string, values []any, budget int) (string, []any) {
	guard, guardArgs := p.bucketWitness(alias, "")
	network, networkArgs := p.scopedCandidates(alias, "", seek)
	// The predicate is only a necessary condition. Probe membership by key
	// and apply the complete policy before accepting a title from that side.
	membership, membershipArgs := p.dims("f", alias, "")
	query := "SELECT CASE WHEN (" + guard + ") IS NULL THEN NULL ELSE (" +
		"WITH network_keys AS MATERIALIZED (" + network + " LIMIT ?)," +
		" predicate_keys AS MATERIALIZED (SELECT d.key FROM " + driver + " LIMIT ?)" +
		" SELECT COALESCE((SELECT n.key FROM network_keys n CROSS JOIN catalog_titles t" +
		" WHERE t.key=n.key AND (" + p.where + ") LIMIT 1)," +
		" CASE WHEN (SELECT COUNT(*) FROM network_keys)<? THEN NULL ELSE" +
		" COALESCE((SELECT d.key FROM predicate_keys d CROSS JOIN catalog_titles t WHERE t.key=d.key" +
		" AND EXISTS (SELECT 1 FROM network_index_members f WHERE f.key=d.key AND " + membership + " LIMIT 1 OFFSET 0)" +
		" AND (" + p.where + ") LIMIT 1)," +
		" CASE WHEN (SELECT COUNT(*) FROM predicate_keys)<? THEN NULL ELSE -1 END) END)) END"
	args := append(guardArgs, networkArgs...)
	args = append(args, budget)
	args = append(args, values...)
	args = append(args, budget)
	args = append(args, p.params...)
	args = append(args, budget)
	args = append(args, membershipArgs...)
	args = append(args, p.params...)
	return query, append(args, budget)
}

// scopedCandidates uses the count buckets to seek membership by scope,
// studio, eligibility and rating. Structured rules also constrain the facet
// index. No viewer policy is applied until the caller has bounded this stream.
func (p networkReadPlan) scopedCandidates(alias, name string, seek libraryfilter.NetworkFacetSeek) (string, []any) {
	if seek.Genre || seek.Year {
		dims, params := p.dims("f", alias, name)
		from := "network_index_facets f"
		if !seek.Genre {
			dims += " AND f.genre=''"
		}
		if p.dialect == store.SQLite {
			if seek.Year {
				from += p.indexedBy("network_index_facets_year")
			} else {
				from += p.indexedBy("network_index_facets_rating")
			}
		}
		return "SELECT f.key FROM " + from + " WHERE " + dims + " AND (" + seek.Where + ")", append(params, seek.Args...)
	}
	dims, args := p.dims("b", alias, name)
	member := strings.ReplaceAll(networkBucketMatch, "m.", "f.") + " AND (" + seek.Where + ")"
	memberArgs := append([]any(nil), seek.Args...)
	dims += " AND b.titles>0"
	if p.browsable {
		dims += " AND b.eligible=1"
		member += " AND f.released_ts<=?"
		memberArgs = append(memberArgs, p.now)
	}
	if p.dialect == store.Postgres {
		return "SELECT n.key FROM network_index_counts b CROSS JOIN LATERAL (SELECT f.key FROM network_index_members f WHERE " +
			member + " OFFSET 0) n WHERE " + dims, append(memberArgs, args...)
	}
	return "SELECT f.key FROM network_index_counts b CROSS JOIN network_index_members f WHERE " + dims +
		" AND " + member, append(args, memberArgs...)
}

// Ranking needs all eligible candidates. Find which index range exhausts
// first with the same bounded prefixes, then sort only the smaller side.
func (c *Catalog) networkPageDirections(ctx context.Context, p networkReadPlan, name string) ([]networkPagePath, bool, error) {
	var preferred []networkPagePath
	for i, seek := range p.seeks {
		driver, values := p.policyDriver(seek)
		if driver == "" {
			continue
		}
		if preferred == nil {
			guard, args := p.bucketWitness("?", name)
			var exists bool
			if err := c.db.QueryRowContext(ctx, "SELECT EXISTS ("+guard+")", args...).Scan(&exists); err != nil || !exists {
				return nil, !exists, err
			}
			preferred = make([]networkPagePath, len(p.seeks))
		}
		tracked, args := trackedNetworkKeywords(seek.Keywords)
		var watched bool
		if err := c.db.QueryRowContext(ctx, "SELECT "+tracked, args...).Scan(&watched); err != nil {
			return nil, false, err
		}
		if watched {
			continue
		}
		network, networkArgs := p.scopedCandidates("?", name, seek)
		query := "SELECT CASE WHEN (SELECT COUNT(*) FROM (" + network +
			" LIMIT ?) n)<? THEN 1 WHEN (SELECT COUNT(*) FROM (SELECT d.key FROM " + driver +
			" LIMIT ?) k)<? THEN 2 ELSE 0 END"
		for budget := networkProbeBatch; ; budget *= 2 {
			args := append(append([]any{}, networkArgs...), budget, budget)
			args = append(args, values...)
			args = append(args, budget, budget)
			var side int
			if err := c.db.QueryRowContext(ctx, query, args...).Scan(&side); err != nil {
				return nil, false, err
			}
			if side != 0 {
				if side == 1 {
					preferred[i] = networkPageScoped
				}
				break
			}
		}
	}
	return preferred, false, nil
}

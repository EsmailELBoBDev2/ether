package catalog

import (
	"cmp"
	"context"
	"errors"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/braedonsaunders/ether/internal/contentrating"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/libraryfilter"
	"github.com/braedonsaunders/ether/internal/store"
)

// HomeNetworkPresence batches visible membership checks across all aliases.
func (c *Catalog) HomeNetworkPresence(ctx context.Context, filters []core.Filter, names []string) (map[string]core.RatingKey, error) {
	if len(filters) == 0 || len(names) == 0 {
		return nil, nil
	}
	now := c.now().Unix()
	plans := make([]networkReadPlan, 0, len(filters))
	for _, filter := range filters {
		p, err := c.networkPlan(ctx, filter, now)
		if err != nil {
			return nil, err
		}
		plans = append(plans, p)
	}
	query, args := networkPresenceQuery(plans, names, store.DialectOf(c.db))
	ctx, cancel := networkPreviewBudget(ctx, plans)
	if cancel != nil {
		defer cancel()
	}
	rows, err := c.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, networkPreviewError(ctx, err)
	}
	defer rows.Close()
	found := make(map[string]core.RatingKey, len(names))
	for rows.Next() {
		var name string
		var key core.RatingKey
		if err := rows.Scan(&name, &key); err != nil {
			return nil, networkPreviewError(ctx, err)
		}
		if key != 0 {
			found[name] = key
		}
	}
	return found, networkPreviewError(ctx, rows.Err())
}

func networkPreviewBudget(ctx context.Context, plans []networkReadPlan) (context.Context, context.CancelFunc) {
	for _, plan := range plans {
		if plan.preview && slices.ContainsFunc(plan.seeks, func(seek libraryfilter.NetworkFacetSeek) bool { return len(seek.Keywords) > 0 }) {
			return context.WithTimeoutCause(ctx, 8*time.Millisecond, core.ErrNetworkPreviewPending)
		}
	}
	return ctx, nil
}

func networkPreviewError(ctx context.Context, err error) error {
	if err != nil && errors.Is(context.Cause(ctx), core.ErrNetworkPreviewPending) {
		core.MarkNetworkPreviewPending(ctx)
		return core.ErrNetworkPreviewPending
	}
	return err
}

func networkPresenceQuery(plans []networkReadPlan, names []string, dialect store.Dialect) (string, []any) {
	var aliases, probes []string
	var args []any
	for _, name := range names {
		aliases = append(aliases, "(CAST(? AS TEXT))")
		args = append(args, name)
	}
	for _, p := range plans {
		query, params := p.bucketWitness("a.alias", "")
		if p.where != "" {
			query, params = p.visibleNetworkMembers("a.alias", "")
			query = "SELECT m.key FROM (" + query + ") m LIMIT 1"
		}
		probes = append(probes, "SELECT ("+query+") AS hit")
		args = append(args, params...)
	}
	head := "WITH aliases(alias) AS (VALUES " + strings.Join(aliases, ",") + ")"
	best := "(SELECT MAX(hit) FROM (" + strings.Join(probes, " UNION ALL ") + ") probes)"
	if dialect == store.SQLite && slices.ContainsFunc(names, func(name string) bool { return !store.IsASCII(name) }) {
		// SQLite stores built-in LOWER keys so the write triggers can run on
		// stock connections. Use the existing vocabulary to resolve Unicode
		// aliases to those same stored keys.
		head += ", spellings(name,alias) AS (SELECT alias,alias FROM aliases UNION " +
			"SELECT a.alias,LOWER(n.studio) FROM aliases a CROSS JOIN catalog_studio_names n " +
			"WHERE a.alias GLOB '" + store.SQLiteNonASCIIGlob + "' AND n.studio_fold=a.alias UNION " +
			"SELECT a.alias,LOWER(n.studio) FROM aliases a CROSS JOIN catalog_studio_names n " +
			"WHERE a.alias GLOB '" + store.SQLiteNonASCIIGlob + "' AND n.studio_fold IS NULL AND n.studio GLOB '" +
			store.SQLiteNonASCIIGlob + "' AND unicode_lower(n.studio)=a.alias)"
		return head + " SELECT a.name,COALESCE(MAX(" + best + "),0) FROM spellings a GROUP BY a.name", args
	}
	return head + " SELECT a.alias,COALESCE(" + best + ",0) FROM aliases a", args
}

type networkReadPlan struct {
	scopes          []string
	lo, hi          int
	owned           bool
	now             int64
	where           string // nonempty when the indexed bucket alone cannot prove visibility
	params          []any
	seeks           []libraryfilter.NetworkFacetSeek
	dialect         store.Dialect
	browsable       bool
	indexedBy       func(string) string
	recordingViewer int64
	preview         bool
}

func networkScopes(f core.Filter) []string {
	if f.CollectionMembers != 0 {
		return []string{"collection:" + strconv.FormatInt(f.CollectionMembers, 10)}
	}
	if source := arrLibrarySource(f); source != "" {
		return []string{"arr:" + source}
	}
	manual := "manual:" + strconv.FormatInt(int64(f.ManualLibraryID), 10)
	switch {
	case hasRestrictedCatalogueSources(f.CatalogueSources):
		scopes := []string{}
		for _, source := range f.CatalogueSources {
			scopes = append(scopes, "source:"+core.CatalogueSourceStorageKey(source))
		}
		if slices.Contains(f.CatalogueSources, string(core.MetadataManual)) {
			scopes = append(scopes, "manual-all")
		} else if f.ManualLibraryID != 0 {
			scopes = append(scopes, manual)
		}
		return scopes
	case f.ManualLibraryID != 0:
		return []string{"nonmanual", manual}
	default:
		return []string{"nonmanual", "manual-all"}
	}
}

func (c *Catalog) networkPlan(ctx context.Context, filter core.Filter, now int64) (networkReadPlan, error) {
	f := c.viewerPaging(ctx, normalizeConsoleFilter(filter))
	f.CatalogCandidates = false
	p := networkReadPlan{scopes: networkScopes(f), hi: math.MaxInt32, owned: ownedLibrarySource(f), now: now, dialect: store.DialectOf(c.db), recordingViewer: f.CatalogViewerID}
	p.preview = core.IsNetworkPreview(ctx) || f.RuleVisibility != ""
	if f.MaxContentRating != "" {
		p.lo, p.hi = 1, int(contentrating.EnforceLevelOf(f.MaxContentRating))
	}
	if f.MinContentRating != "" {
		level := contentrating.EnforceLevelOf(f.MinContentRating)
		if level == contentrating.Unrated {
			p.hi = -1
		}
		p.lo = max(p.lo, 1, int(level))
	}

	// These fields are either part of the bound index dimensions or have
	// no effect on shows. Leave unfamiliar predicates on the exact path.
	rest := f
	rest.Type, rest.LocalOnly = "", false
	rest.CollectionMembers, rest.CatalogueSources, rest.ManualLibraryID = 0, nil, 0
	rest.MaxContentRating, rest.MinContentRating, rest.CatalogViewerID, rest.CatalogRuleRevision = "", "", 0, 0
	rest.HiddenMovieSeq, rest.HiddenEpisodeSeq = 0, 0
	rest.DigitalDiscovery, rest.DigitalDateEvidence, rest.HomeReleaseOffsetDays = false, false, 0
	clearGateFields(&rest)
	policy := c.libraryViewerPolicy(f, f.CatalogViewerID, false)
	passive := policy == nil || policy.Passive()
	gate, _ := c.showGateSQL("t", f, now)
	pinned := false
	if c.playbackPins.Load() != nil {
		pins := c.pinSnapshot()
		pinned = len(pins.shows)+len(pins.keys) > 0
	}
	arr := arrLibrarySource(f)
	p.browsable = !p.owned && !pinned
	if filterUnset(rest) && passive && (p.owned || (gate == "" && !pinned)) && arr == "" &&
		!(f.CollectionMembers != 0 && (hasRestrictedCatalogueSources(f.CatalogueSources) || f.ManualLibraryID != 0)) {
		return p, nil
	}
	var err error
	p.where, p.params, err = c.browseWhereForCandidates(f, false, browseAllTiers, c.config(), now, false, true)
	if err != nil {
		return p, err
	}
	if clause, args := p.recordingPredicate("t.key"); clause != "" {
		p.where += " AND " + clause
		p.params = append(p.params, args...)
	}
	p.indexedBy = c.indexedBy
	p.seeks, err = c.networkSeeks(f, p.dialect)
	return p, err
}

func (p networkReadPlan) dims(table, alias, name string) (string, []any) {
	var args []any
	for _, scope := range p.scopes {
		args = append(args, scope)
	}
	studio := table + ".studio=" + alias
	if alias == "?" {
		if p.dialect == store.SQLite && !store.IsASCII(name) {
			fold, values := store.FoldShadowEqSQL(p.dialect, "n.studio", "n.studio_fold", name)
			studio = table + ".studio IN (SELECT LOWER(n.studio) FROM catalog_studio_names n WHERE " + fold + ")"
			args = append(args, values...)
		} else {
			args = append(args, name)
		}
	}
	q := table + ".scope IN (" + placeholders(len(p.scopes)) + ") AND " + studio +
		" AND " + table + ".rating_rank BETWEEN ? AND ?"
	return q, append(args, p.lo, p.hi)
}

const networkBucketMatch = "m.scope=b.scope AND m.studio=b.studio AND m.eligible=b.eligible AND m.rating_rank=b.rating_rank"

func (p networkReadPlan) visibleNetworkMembers(alias, name string) (string, []any) {
	from, dims, args := p.policyMembers(alias, name)
	const columns = "t.key,t.popularity,t.released_ts"
	match := "t.key=m.key AND (" + p.where + ")"
	if p.dialect == store.Postgres {
		return "SELECT " + columns + " FROM (SELECT m.key FROM " + from + " WHERE " + dims + ") m" +
				" CROSS JOIN LATERAL (SELECT " + columns + " FROM catalog_titles t WHERE " + match + " OFFSET 0) t",
			append(args, p.params...)
	}
	return "SELECT " + columns + " FROM " + from + " CROSS JOIN catalog_titles t WHERE " + dims + " AND " + match,
		append(args, p.params...)
}

// policyMembers intersects the network and its safe indexed rule selectors
// first. The calling query still evaluates the full SQL visibility predicate.
func (p networkReadPlan) policyMembers(alias, name string) (string, string, []any) {
	if p.seeks == nil {
		dims, args := p.dims("m", alias, name)
		return "network_index_members m", dims, args
	}
	if len(p.seeks) == 0 {
		return "network_index_members m", "1=0", nil
	}
	var queries []string
	var args []any
	for _, seek := range p.seeks {
		if len(seek.TitleKeys) > 0 {
			dims, params := p.dims("f", alias, name)
			queries = append(queries, "SELECT f.key FROM catalog_titles k CROSS JOIN network_index_members f WHERE k.key IN ("+
				placeholders(len(seek.TitleKeys))+") AND f.key=k.key AND "+dims)
			for _, key := range seek.TitleKeys {
				args = append(args, key)
			}
			args = append(args, params...)
			continue
		}
		if seek.Score != "" && len(seek.Keywords) == 0 {
			query, params := p.scoreCandidates(alias, name, seek)
			queries = append(queries, query)
			args = append(args, params...)
			continue
		}
		if len(seek.Keywords) > 0 {
			query, params := p.keywordCandidates(alias, name, seek)
			queries = append(queries, "SELECT m.key FROM ("+query+") m")
			args = append(args, params...)
			continue
		}
		if seek.FactField != "" {
			query, params := p.factCandidates(alias, name, seek)
			queries = append(queries, query)
			args = append(args, params...)
		}
		dims, params := p.dims("f", alias, name)
		const facets = "network_index_facets f"
		if !seek.Genre {
			dims += " AND f.genre=''"
		}
		index := "network_index_facets_rating"
		if seek.Year {
			index = "network_index_facets_year"
		}
		args = append(append(args, params...), seek.Args...)
		guard := ""
		if seek.FactField != "" {
			guard = " AND NOT EXISTS (SELECT 1 FROM network_index_rule_fields WHERE field=?)"
			args = append(args, seek.FactField)
		}
		queries = append(queries, "SELECT f.key FROM "+facets+p.indexedBy(index)+" WHERE "+dims+" AND ("+seek.Where+")"+guard)
	}
	return "(" + strings.Join(queries, " UNION ALL ") + ") m", "1=1", args
}

func (c *Catalog) networkSeeks(f core.Filter, dialect store.Dialect) ([]libraryfilter.NetworkFacetSeek, error) {
	var seeks []libraryfilter.NetworkFacetSeek
	for _, group := range []struct {
		rules    []core.LibraryExclusion
		fallback string
	}{{f.ExtraRules, f.ExtraFallback}, {f.TabRules, f.TabFallback}} {
		if group.fallback != "hide" {
			continue
		}
		policy, err := c.compileLibraryRulesModeForViewer(group.rules, group.fallback, false, f.CatalogViewerID)
		if err != nil {
			return nil, err
		}
		covered := libraryBrowsePolicy(f, policy).ForDialect(dialect).NetworkFacetSeeks()
		switch {
		case covered == nil || len(covered) > 64:
			continue
		case len(covered) == 0:
			return covered, nil
		case seeks == nil:
			seeks = covered
		default:
			// Conditions from the two policies are conjunctive. Keep the
			// leading restrictive policy when both have positive genres,
			// since the two genre terms can match different facet rows.
			if len(seeks)*len(covered) <= 64 {
				var combined []libraryfilter.NetworkFacetSeek
				for _, a := range seeks {
					for _, b := range covered {
						combined = append(combined, a.And(b))
					}
				}
				seeks = combined
			}
		}
	}
	genres := f.Genres
	if f.Kids {
		genres = []string{"Kids"}
	}
	var keywords []string
	for _, keyword := range f.Keywords {
		if keyword = strings.ToLower(strings.TrimSpace(keyword)); keyword != "" {
			keywords = []string{keyword}
			break
		}
	}
	if len(keywords) == 0 && f.Anime {
		keywords = []string{"anime"}
	}
	var score []string
	var scoreArgs []any
	if f.MinRating > 0 {
		score = append(score, "r.rating>=?")
		scoreArgs = append(scoreArgs, f.MinRating)
	}
	if f.MaxRating > 0 {
		op := "<=?"
		if f.MaxRatingExclusive {
			op = "<?"
		}
		score = append(score, "r.rating>0 AND r.rating"+op)
		scoreArgs = append(scoreArgs, f.MaxRating)
	}
	if seeks == nil {
		if len(genres) == 0 && f.YearFrom <= 0 && f.YearTo <= 0 && len(f.Years) == 0 && len(keywords) == 0 && len(score) == 0 {
			return nil, nil
		}
		seeks = []libraryfilter.NetworkFacetSeek{{Where: "1=1"}}
	}
	for i := range seeks {
		seek := &seeks[i]
		if len(seek.Keywords) == 0 {
			seek.Keywords = keywords
		}
		if seek.Score == "" && len(score) > 0 {
			seek.Score, seek.ScoreArgs = strings.Join(score, " AND "), scoreArgs
		}
		if !seek.Genre && len(genres) > 0 {
			fold := "LOWER(?)"
			if dialect == store.SQLite {
				fold = "unicode_lower(?)"
			}
			marks := make([]string, 0, len(genres))
			for _, genre := range genres {
				marks = append(marks, fold)
				seek.Args = append(seek.Args, genre)
			}
			genreColumn := "f.genre"
			if dialect == store.SQLite && slices.ContainsFunc(genres, func(genre string) bool { return !store.IsASCII(genre) }) {
				genreColumn = "unicode_lower(f.genre)"
			}
			seek.Where += " AND " + genreColumn + " IN (" + strings.Join(marks, ",") + ")"
			seek.Genre = true
		}
		if f.YearFrom > 0 {
			seek.Where += " AND f.year>=?"
			seek.Args = append(seek.Args, f.YearFrom)
			seek.Year = true
		}
		if f.YearTo > 0 {
			seek.Where += " AND f.year BETWEEN 1 AND ?"
			seek.Args = append(seek.Args, f.YearTo)
			seek.Year = true
		}
		if len(f.Years) > 0 {
			seek.Where += " AND f.year IN (" + placeholders(len(f.Years)) + ")"
			for _, year := range f.Years {
				seek.Args = append(seek.Args, year)
			}
			seek.Year = true
		}
	}
	return seeks, nil
}

func (p networkReadPlan) recordingPredicate(key string) (string, []any) {
	if p.recordingViewer == 0 {
		return "", nil
	}
	return "NOT EXISTS (SELECT 1 FROM state_recording_hidden h WHERE h.user_id=? AND h.item_key=" + key + ")", []any{p.recordingViewer}
}

func (p networkReadPlan) bucketWitness(alias, name string) (string, []any) {
	dims, args := p.dims("b", alias, name)
	dims += " AND b.titles>0"
	witness := "(SELECT m.key FROM network_index_members m WHERE " + networkBucketMatch
	var witnessArgs []any
	if p.browsable {
		witness += " AND m.released_ts<=?"
		dims += " AND b.eligible=1"
		witnessArgs = append(witnessArgs, p.now)
	}
	if clause, values := p.recordingPredicate("m.key"); clause != "" {
		witness += " AND " + clause
		witnessArgs = append(witnessArgs, values...)
	}
	args = append(append(slices.Clone(witnessArgs), args...), witnessArgs...)
	witness += " ORDER BY m.released_ts,m.key LIMIT 1)"
	return "SELECT " + witness + " FROM network_index_counts b WHERE " + dims +
		" AND " + witness + " IS NOT NULL LIMIT 1", args
}

func (c *Catalog) HomeNetworkFacet(ctx context.Context, filter core.Filter, name string, limit int) ([]core.Title, error) {
	p, err := c.networkPlan(ctx, filter, c.now().Unix())
	if err != nil {
		return nil, err
	}
	name = strings.ToLower(name)
	const order = " ORDER BY m.popularity DESC,m.released_ts DESC,m.key LIMIT ?"
	if p.where != "" {
		query, args := p.visibleNetworkMembers("?", name)
		ctx, cancel := networkPreviewBudget(ctx, []networkReadPlan{p})
		if cancel != nil {
			defer cancel()
		}
		titles, err := c.networkTitles(ctx, "SELECT DISTINCT m.key,m.popularity,m.released_ts FROM ("+query+") m"+order, append(args, limit))
		return titles, networkPreviewError(ctx, err)
	}
	dims, args := p.dims("b", "?", name)
	query := "SELECT b.scope,b.studio,b.eligible,b.rating_rank FROM network_index_counts b WHERE " + dims + " AND b.titles>0"
	if !p.owned {
		query += " AND b.eligible=1"
	}
	buckets, err := c.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	type bucket struct {
		scope, studio  string
		eligible, rank int
	}
	var existing []bucket
	for buckets.Next() {
		var b bucket
		if err := buckets.Scan(&b.scope, &b.studio, &b.eligible, &b.rank); err != nil {
			buckets.Close()
			return nil, err
		}
		existing = append(existing, b)
	}
	buckets.Close()
	if err := buckets.Err(); err != nil {
		return nil, err
	}
	var items []core.Title
	seen := map[core.RatingKey]bool{}
	for _, b := range existing {
		q := "SELECT m.key,m.popularity,m.released_ts FROM network_index_members m WHERE m.scope=? AND m.studio=? AND m.eligible=? AND m.rating_rank=?"
		params := []any{b.scope, b.studio, b.eligible, b.rank}
		if !p.owned {
			q += " AND m.released_ts<=?"
			params = append(params, p.now)
		}
		if clause, values := p.recordingPredicate("m.key"); clause != "" {
			q += " AND " + clause
			params = append(params, values...)
		}
		group, err := c.networkTitles(ctx, q+order, append(params, limit))
		if err != nil {
			return nil, err
		}
		for _, item := range group {
			if !seen[item.Key] {
				items = append(items, item)
				seen[item.Key] = true
			}
		}
	}
	slices.SortFunc(items, func(a, b core.Title) int {
		return cmp.Or(cmp.Compare(b.Popularity, a.Popularity), b.Released.Compare(a.Released), cmp.Compare(a.Key, b.Key))
	})
	return items[:min(len(items), limit)], nil
}

func (c *Catalog) networkTitles(ctx context.Context, query string, args []any) ([]core.Title, error) {
	rows, err := c.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var items []core.Title
	for rows.Next() {
		var title core.Title
		var released int64
		if err := rows.Scan(&title.Key, &title.Popularity, &released); err != nil {
			return nil, err
		}
		if released != 0 {
			title.Released = time.Unix(released, 0)
		}
		items = append(items, title)
	}
	return items, rows.Err()
}

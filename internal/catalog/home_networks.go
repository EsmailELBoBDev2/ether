package catalog

import (
	"cmp"
	"context"
	"crypto/sha256"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/braedonsaunders/ether/internal/contentrating"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/reqmemo"
	"github.com/braedonsaunders/ether/internal/viewerpolicy"
)

// HomeNetworkPresence reads the whole rail in one statement. In the common
// case it visits only populated studio/library/rating buckets and does one
// ordered key lookup per bucket. Complex rules are checked against the
// matching facet's scoped member index and stop at their first visible title.
func (c *Catalog) HomeNetworkPresence(ctx context.Context, filters []core.Filter, names []string, memo core.HomeNetworkMemo) (map[string]core.RatingKey, error) {
	if len(filters) == 0 || len(names) == 0 {
		return nil, nil
	}
	var aliases, probes []string
	var args []any
	for _, name := range names {
		aliases = append(aliases, "(CAST(? AS TEXT))")
		args = append(args, name)
	}
	now := c.now().Unix()
	gateRevisions := make([]uint64, 0, len(filters))
	for _, filter := range filters {
		p, err := c.networkPlan(ctx, filter, now)
		if err != nil {
			return nil, err
		}
		query, params := p.presence("a.alias")
		probes = append(probes, "("+query+")")
		args = append(args, params...)
		gateRevisions = append(gateRevisions, filter.GateRev)
	}
	query := "WITH aliases(alias) AS (VALUES " + strings.Join(aliases, ",") +
		") SELECT a.alias,COALESCE(" + strings.Join(probes, ",") + ",0) FROM aliases a"
	read := func() (map[string]core.RatingKey, error) {
		rows, err := c.db.QueryContext(ctx, query, args...)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		found := make(map[string]core.RatingKey, len(names))
		for rows.Next() {
			var name string
			var key core.RatingKey
			if err := rows.Scan(&name, &key); err != nil {
				return nil, err
			}
			if key != 0 {
				found[name] = key
			}
		}
		return found, rows.Err()
	}
	if memo == nil {
		return read()
	}
	epoch, err := reqmemo.Do(ctx, "home-network-policy-epoch", func() (int64, error) {
		return viewerpolicy.Read(ctx, c.db)
	})
	if err != nil {
		return read()
	}
	key := sha256.Sum256(fmt.Appendf(nil, "%d:%d:%v:%q:%#v", c.WriteGeneration(), epoch, gateRevisions, query, args))
	return memo(string(key[:]), read)
}

type networkReadPlan struct {
	scopes     []string
	lo, hi     int
	owned      bool
	now        int64
	where      string // nonempty when the indexed bucket alone cannot prove visibility
	params     []any
	ruleWindow bool
	ruleIndex  string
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
		return []string{"global"}
	}
}

func (c *Catalog) networkPlan(ctx context.Context, filter core.Filter, now int64) (networkReadPlan, error) {
	f := c.viewerPaging(ctx, normalizeConsoleFilter(filter))
	f.CatalogCandidates = false
	p := networkReadPlan{scopes: networkScopes(f), hi: math.MaxInt32, owned: ownedLibrarySource(f), now: now}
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
	p.ruleWindow = len(f.ExtraRules) > 0 || (f.ExtraFallback != "" && f.ExtraFallback != "show")
	if p.ruleWindow {
		p.ruleIndex = c.indexedBy("network_index_policy")
	}
	gate, _ := c.showGateSQL("t", f, now)
	pinned := false
	if c.playbackPins.Load() != nil {
		pins := c.pinSnapshot()
		pinned = len(pins.shows)+len(pins.keys) > 0
	}
	arr := arrLibrarySource(f)
	if filterUnset(rest) && passive && (p.owned || (gate == "" && !pinned)) && arr == "" &&
		!(f.CollectionMembers != 0 && (hasRestrictedCatalogueSources(f.CatalogueSources) || f.ManualLibraryID != 0)) {
		return p, nil
	}
	var err error
	p.where, p.params, err = c.browseWhereForCandidates(f, false, browseAllTiers, c.config(), now, false, true)
	return p, err
}

func (p networkReadPlan) dims(table, alias, name string) (string, []any) {
	var args []any
	for _, scope := range p.scopes {
		args = append(args, scope)
	}
	if alias == "?" {
		args = append(args, name)
	}
	q := table + ".scope IN (" + placeholders(len(p.scopes)) + ") AND " + table + ".studio=" + alias +
		" AND " + table + ".rating_rank BETWEEN ? AND ?"
	return q, append(args, p.lo, p.hi)
}

const networkBucketMatch = "m.scope=b.scope AND m.studio=b.studio AND m.eligible=b.eligible AND m.rating_rank=b.rating_rank"

// Rule libraries can evaluate arbitrary metadata predicates. Check them
// against a fixed, ordered index window and fail closed when no title in
// that window proves visibility. Use the same window when opening the card.
const networkRuleWindow = 256

func (p networkReadPlan) policyMembers(alias, name string) (string, string, []any) {
	dims, args := p.dims("m", alias, name)
	if !p.ruleWindow {
		return "network_index_members m", dims, args
	}
	query := "(SELECT m.key,m.popularity,m.released_ts FROM network_index_members m" + p.ruleIndex + " WHERE " + dims +
		" ORDER BY m.scope,m.studio,m.rating_rank,m.eligible,m.released_ts,m.key LIMIT ?) m"
	return query, "1=1", append(args, networkRuleWindow)
}

func (p networkReadPlan) presence(alias string) (string, []any) {
	if p.where != "" {
		from, dims, args := p.policyMembers(alias, "")
		return "SELECT m.key FROM " + from + " CROSS JOIN catalog_titles t WHERE " +
			dims + " AND t.key=m.key AND (" + p.where + ") LIMIT 1", append(args, p.params...)
	}
	dims, args := p.dims("b", alias, "")
	dims += " AND b.titles>0"
	witness := "(SELECT m.key FROM network_index_members m WHERE " + networkBucketMatch
	if !p.owned {
		witness += " AND m.released_ts<=?"
		dims += " AND b.eligible=1"
		args = append(append([]any{p.now}, args...), p.now)
	}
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
		from, dims, args := p.policyMembers("?", name)
		return c.networkTitles(ctx, "SELECT DISTINCT m.key,m.popularity,m.released_ts FROM "+from+" CROSS JOIN catalog_titles t WHERE "+
			dims+" AND t.key=m.key AND ("+p.where+")"+order, append(append(args, p.params...), limit))
	}
	dims, args := p.dims("b", "?", name)
	query := "SELECT b.scope,b.eligible,b.rating_rank FROM network_index_counts b WHERE " + dims + " AND b.titles>0"
	if !p.owned {
		query += " AND b.eligible=1"
	}
	buckets, err := c.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	type bucket struct {
		scope          string
		eligible, rank int
	}
	var existing []bucket
	for buckets.Next() {
		var b bucket
		if err := buckets.Scan(&b.scope, &b.eligible, &b.rank); err != nil {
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
		params := []any{b.scope, name, b.eligible, b.rank}
		if !p.owned {
			q += " AND m.released_ts<=?"
			params = append(params, p.now)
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

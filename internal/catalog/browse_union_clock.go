package catalog

import (
	"context"
	"database/sql"
	"reflect"
	"strings"
	"time"

	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/lru"
)

type titleUnionClock struct {
	at         int64
	membership titleUnionBoundaries
	order      titleUnionBoundaries
}

type titleUnionBoundaries struct {
	parts []string
	args  []any
	binds [][]any
}

func (b *titleUnionBoundaries) add(query string, args ...any) {
	for i, p := range b.parts {
		if p == query && reflect.DeepEqual(b.binds[i], args) {
			return
		}
	}
	b.parts = append(b.parts, query)
	b.binds = append(b.binds, args)
	b.args = append(b.args, args...)
}

type titleUnionGate struct {
	from  int64
	until int64
}

func titleUnionGateOffsets(f core.Filter, now int64) core.Filter {
	base := gateNowTS(f, now)
	if f.MovieGateCutoff != 0 {
		f.MovieGateCutoff -= base
	}
	if f.ShowGateCutoff != 0 {
		f.ShowGateCutoff -= base
	}
	if f.GateSeedCutoff != 0 {
		f.GateSeedCutoff -= base
	}
	f.GateNow = 0
	return f
}

func (c *Catalog) titleUnionFilterKey(f core.Filter, now int64) string {
	policy := c.evidencePolicy() + c.consoleGateKey(f)
	if hasConsoleGate(f) {
		if provider := c.consoleGateFilter.Load(); provider != nil {
			gate := titleUnionGateOffsets((*provider)(), now)
			policy += "|" + core.BrowseFilterKey(gate)
		} else if provider := c.consoleGatePolicies.Load(); provider != nil {
			movie, show := (*provider)()
			policy += "|" + movie + "|" + show
		}
	}
	return policy + "|" + core.BrowseFilterKey(titleUnionGateOffsets(c.policyKeyFilter(f), now))
}

// Track the next stored date that could change membership or ordering.
// Evidence publications, policy edits and library writes use the ordinary
// revision stamp. A scope with no pending dates has no clock expiration.
func (c *Catalog) titleUnionClock(filters []core.Filter, cfg config.Catalog, now time.Time, order core.SortOrder, native core.TitleBrowseRank) titleUnionClock {
	ts := now.Unix()
	clock := titleUnionClock{at: ts}
	var hasMovies, hasShows bool
	for _, f := range filters {
		movie, show := f.Type != core.TypeShow, f.Type != core.TypeMovie
		hasMovies, hasShows = hasMovies || movie, hasShows || show
		if !ownedLibrarySource(f) || f.KnownAddedDate {
			if movie {
				clock.membership.releases("movie", ts, 0)
			}
			if show {
				clock.membership.releases("show", ts, 0)
			}
		}
		if show && (f.AddedAfter != 0 || f.AddedBefore != 0) {
			clock.membership.releases("episode", ts, 0)
		}
		if !ownedLibrarySource(f) {
			clock.membership.availability(f, movie, show, ts)
			if movie && cfg.ReleaseMode == config.ModeDigital && !(f.DigitalDiscovery && f.HiddenMovieSeq != 0) {
				cutoff := homeReleaseCutoff(now)
				clock.membership.add("SELECT MIN(t.released_ts)+? AS boundary FROM catalog_titles t WHERE t.type='movie' AND t.release_known=1 AND t.adult=0 AND t.released_ts>=? AND NOT EXISTS (SELECT 1 FROM catalog_home_release h WHERE h.key=t.key AND h.checked=1 AND h.earliest_ts<>0 LIMIT 1 OFFSET 0)",
					ts-cutoff+1, cutoff)
				clock.membership.homeReleases(ts, cfg.HomeReleaseOffsetDays)
			}
			if movie && f.DigitalDiscovery && f.DigitalDateEvidence && f.HiddenMovieSeq == 0 {
				clock.membership.homeReleases(ts, f.HomeReleaseOffsetDays)
			}
		}
		if hasConsoleGate(f) {
			if provider := c.consoleGateFilter.Load(); provider != nil {
				clock.membership.availability((*provider)(), movie, show, ts)
			}
		}
		policy := c.evidencePolicy()
		if f.Playable != "" || len(f.Qualities)+len(f.EvidenceResolutions)+len(f.EvidenceHDR) != 0 {
			clock.membership.add("SELECT MIN(verified_until) AS boundary FROM catalog_release_evidence WHERE policy=? AND verified_until>?", policy, ts)
		}
		if f.DebridCached != "" {
			for _, cached := range []int{0, 1} {
				clock.membership.add("SELECT MIN(cache_until) AS boundary FROM catalog_release_evidence WHERE policy=? AND cached=? AND cache_until>?", policy, cached, ts)
			}
		}
		if len(f.EvidenceAudioLanguages) != 0 {
			clock.membership.add("SELECT MIN(verified_until) AS boundary FROM catalog_release_audio_langs WHERE policy=? AND verified_until>?", policy, ts)
		}
	}
	if order == core.SortAdded && native.MembershipSQL != "" {
		for _, source := range []struct {
			include bool
			typ     string
			key     string
		}{
			{hasMovies, "movie", "upcoming.key"},
			{hasShows, "show", "upcoming.key"},
			{hasShows, "episode", "upcoming.show_key"},
		} {
			if !source.include {
				continue
			}
			// Only already-admitted titles can change position without
			// triggering the separate membership boundary. In particular,
			// airAddedProjection uses all known episode air dates of a show.
			bind := append([]any{source.typ, ts}, native.MembershipArgs...)
			clock.order.add("SELECT MIN(upcoming.released_ts) AS boundary FROM catalog_titles upcoming "+
				"WHERE upcoming.type=? AND upcoming.release_known=1 AND upcoming.released_ts>? "+
				"AND EXISTS (SELECT 1 FROM ("+native.MembershipSQL+") visible WHERE visible.rating_key="+source.key+" LIMIT 1 OFFSET 0)", bind...)
		}
	}
	return clock
}

func (b *titleUnionBoundaries) releases(typ string, now, lag int64) {
	b.add("SELECT MIN(released_ts)+? AS boundary FROM catalog_titles WHERE type=? AND release_known=1 AND adult=0 AND released_ts>?", lag, typ, now-lag)
}

func (b *titleUnionBoundaries) homeReleases(now int64, days int) {
	lag := int64(days) * 86400
	b.add("SELECT MIN(earliest_ts)+? AS boundary FROM catalog_home_release WHERE checked=1 AND earliest_ts<>0 AND earliest_ts>?", lag, now-lag)
}

func (b *titleUnionBoundaries) availability(f core.Filter, movie, show bool, now int64) {
	gNow := gateNowTS(f, now)
	movieGate := movie && f.GatePolicy != "" && f.MovieGateCutoff != 0
	showGate := show && f.ShowGateCutoff != 0 && (f.GatePolicy != "" || f.GateShowAired)
	if movieGate {
		b.releases("movie", now, gNow-f.MovieGateCutoff)
		if f.DigitalDateEvidence {
			b.homeReleases(now, f.HomeReleaseOffsetDays)
		}
		if f.GateUpcomingMovies {
			b.homeReleases(now, 0)
		}
	}
	if showGate {
		b.releases("show", now, gNow-f.ShowGateCutoff)
		b.releases("episode", now, 0)
		if f.GateShowAired {
			b.releases("season", now, 0)
			b.add("SELECT MIN(last_air_ts) AS boundary FROM catalog_titles WHERE type='show' AND adult=0 AND last_air_ts>?", now)
		}
	}
	if (movieGate || showGate) && f.GateSeedCutoff != 0 {
		b.add("SELECT MIN(last_seen)+? AS boundary FROM availability_releases WHERE last_seen>=? AND state='verified'",
			now-f.GateSeedCutoff+1, f.GateSeedCutoff)
	}
}

func (c *Catalog) titleUnionBoundary(ctx context.Context, key titleUnionCountKey, at int64, b titleUnionBoundaries, sources []titleUnionSource) (int64, error) {
	c.cacheMu.Lock()
	if c.titleUnionGates == nil {
		c.titleUnionGates = lru.New(lru.Options[titleUnionCountKey, titleUnionGate]{MaxEntries: 1024})
	}
	gate, ok := c.titleUnionGates.Get(key)
	c.cacheMu.Unlock()
	if ok && gate.from <= at && (gate.until == 0 || at < gate.until) {
		return gate.until, nil
	}
	for _, source := range sources {
		if source.BoundarySQL != "" {
			b.add("SELECT ("+source.BoundarySQL+") AS boundary", source.BoundaryArgs...)
		}
	}
	if len(b.parts) == 0 {
		return 0, nil
	}
	var next sql.NullInt64
	// Each probe uses its own query snapshot time. Keep a boundary that
	// passed during request setup so this request cannot publish past it.
	if err := c.db.QueryRowContext(ctx, "SELECT MIN(boundary) FROM ("+strings.Join(b.parts, " UNION ALL ")+") gates", b.args...).Scan(&next); err != nil {
		return 0, err
	}
	c.cacheMu.Lock()
	c.titleUnionGates.Add(key, titleUnionGate{from: at, until: next.Int64})
	c.cacheMu.Unlock()
	return next.Int64, nil
}

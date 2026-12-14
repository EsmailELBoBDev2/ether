package availability

import (
	"slices"
	"time"

	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/core"
)

// discoverySnapshot owns the inputs for one discovery operation, including its
// nested episode and retained-release reads. It is never cached across calls.
// Config must return an isolated value (as config.Store.Get does). Keep background
// admission on its live settings path so owner pauses still take effect promptly.
type discoverySnapshot struct {
	showUpcomingMovies bool
	now                time.Time
	episodeGateCutoff  time.Time
	availability       config.Availability
	policy             string
	checkScopes        checkScopes
	gatePolicy         string
	sources            sourceSnapshot
	usenet, torrent    bool
}

func (s *Service) discoverySnapshot() discoverySnapshot {
	c := s.cfg()
	var feeds []core.ReleaseFeed
	if s.d.Feeds != nil {
		feeds = slices.Clone(s.d.Feeds.FeedSources())
		for i := range feeds {
			feeds[i].Categories = slices.Clone(feeds[i].Categories)
		}
	}
	a := c.Availability
	a.IndexerIDs = slices.Clone(a.IndexerIDs)
	policy := s.policyForConfig(c)
	usenet := settingsUsable(c, "")
	torrent := settingsUsable(c, core.ProtocolTorrent)
	return discoverySnapshot{
		showUpcomingMovies: c.Catalog.ShowUpcomingMovies,
		now:                s.now(),
		episodeGateCutoff:  s.episodeGateCutoff,
		availability:       a,
		policy:             policy,
		checkScopes:        releaseCheckScopes(c),
		gatePolicy:         computeGatePolicy(policy, usenet, torrent, feeds, a.IndexerIDs),
		sources:            snapshotSources(feeds),
		usenet:             usenet,
		torrent:            torrent,
	}
}

func (input discoverySnapshot) usable(protocol string) bool {
	switch protocol {
	case core.ProtocolTorrent:
		return input.torrent
	case core.ProtocolHTTP, "direct":
		return true
	case "", "usenet":
		return input.usenet
	default:
		return false
	}
}

func (input discoverySnapshot) retentionCutoff() time.Time {
	return input.now.Add(-367 * 24 * time.Hour)
}

func (input discoverySnapshot) upcomingMovie(t core.Title) bool {
	return input.showUpcomingMovies && t.Type == core.TypeMovie && t.IsFutureRelease(input.now)
}

// sourceSnapshot resolves configured origins first and legacy aliases only when
// unique. Source registration and recent-feed support are separate capabilities.
type sourceSnapshot struct {
	all           []core.ReleaseFeed
	byID, aliases map[string]core.ReleaseFeed
}

func snapshotSources(feeds []core.ReleaseFeed) sourceSnapshot {
	s := sourceSnapshot{all: feeds, byID: make(map[string]core.ReleaseFeed, len(feeds)), aliases: make(map[string]core.ReleaseFeed, len(feeds))}
	for _, f := range feeds {
		if f.ID == "" {
			continue
		}
		s.byID[f.ID] = f
		s.addAlias(f.ID, f)
		if f.Name != "" {
			s.addAlias(f.Name, f)
		}
	}
	return s
}

func (s sourceSnapshot) addAlias(label string, f core.ReleaseFeed) {
	if existing, ok := s.aliases[label]; ok && existing.ID != f.ID {
		s.aliases[label] = core.ReleaseFeed{}
		return
	}
	s.aliases[label] = f
}

func (s sourceSnapshot) origin(r core.Release) core.ReleaseFeed {
	if r.IndexerID != "" {
		return s.byID[r.IndexerID]
	}
	return s.aliases[r.Indexer]
}

func (s sourceSnapshot) canUseProbeOrigin(r core.Release) bool {
	f, found := s.aliases[r.Indexer]
	return r.IndexerID == "" && (!found || f.ID != "")
}

func sourceMatches(f core.ReleaseFeed, kind core.MediaType, anime bool) bool {
	if f.AnimeOnly {
		return anime
	}
	family := 2000
	if kind == core.TypeEpisode {
		family = 5000
	}
	return len(f.Categories) == 0 || slices.ContainsFunc(f.Categories, func(cat int) bool { return cat/1000*1000 == family })
}

func (s sourceSnapshot) searchTargets(ids []string, kind core.MediaType, anime bool) []core.ReleaseFeed {
	var general, dedicated []core.ReleaseFeed
	for _, f := range s.all {
		if !selected(ids, f.ID) || !sourceMatches(f, kind, anime) {
			continue
		}
		if f.AnimeOnly {
			dedicated = append(dedicated, f)
		} else {
			general = append(general, f)
		}
	}
	if len(dedicated) > 0 {
		return dedicated
	}
	if len(s.all) == 0 && len(ids) == 0 {
		return []core.ReleaseFeed{{ID: "probe", Name: "probe", Generation: "probe", Supported: true}}
	}
	return general
}

func (input discoverySnapshot) hasRecentFeed(kind core.MediaType, anime bool) bool {
	for _, f := range input.sources.all {
		if f.Supported && selected(input.availability.IndexerIDs, f.ID) && input.usable(f.Protocol) && sourceMatches(f, kind, anime) {
			return true
		}
	}
	return false
}

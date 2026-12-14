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

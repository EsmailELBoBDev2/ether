package availability

import (
	"cmp"
	"context"

	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/releaseparse"
)

// RecordSearch retains descriptors for local reuse. An explicit search or a
// cached answer to it can open the gate for a released title if a source
// passes the owner's quality policy. Search evidence does not verify health.
func (s *Service) RecordSearch(ctx context.Context, t *core.Title, rs []core.Release) {
	purpose := core.IndexerPurpose(ctx)
	interactive := !core.UnattendedIndexerSearch(ctx) && (core.ExplicitPlay(ctx) ||
		purpose == core.IndexerPurposePlayback || purpose == core.IndexerPurposeConsole || purpose == core.IndexerPurposeDetail)
	s.recordSearch(ctx, t, rs, interactive)
}

func (s *Service) recordSearch(ctx context.Context, t *core.Title, rs []core.Release, interactive bool) {
	if t == nil || len(rs) == 0 {
		return
	}
	input := s.discoverySnapshot()
	if !input.evidenceEligible(*t) || !t.IsReleased(input.now) {
		return
	}
	kind := hiddenShows
	if t.Type == core.TypeMovie {
		kind = hiddenMovies
	}
	// Keep the premiere window on the same stronger evidence as the show
	// gate. A search listing alone should not launch a brand-new series.
	premiereWaiting := t.Type == core.TypeEpisode && t.Season == 1 && t.Episode == 1 && input.now.Sub(t.Released) < showEvidence
	canOpen := interactive && s.hasGateTable && !t.Adult &&
		(t.Key.Kind() == core.KindMovie || t.Key.Kind() == core.KindEpisode) && input.needsEvidence(*t) && !premiereWaiting &&
		input.availability.ModeFor(kind) == config.ModePlayable &&
		!s.isGateOpen(ctx, input.gatePolicy, t.Key)
	var candidates []feedPair
	recorded := false
	for _, r := range rs {
		if ctx.Err() != nil {
			return
		}
		if r.ID == "" {
			continue
		}
		f := input.sources.origin(r)
		if f.ID == "" {
			if r.Indexer == "" || !input.sources.canUseProbeOrigin(r) {
				continue
			}
			f = core.ReleaseFeed{ID: "probe", Name: r.Indexer, Generation: "probe", Protocol: r.Protocol, Supported: true}
		}
		if err := s.remember(ctx, f, *t, r, input.policy); err != nil {
			break
		}
		recorded = true
		r.Protocol = cmp.Or(r.Protocol, f.Protocol)
		// A listing needs a serving path before it can count. A torrent
		// or an unresolved stream still needs the existing playback or
		// cache verification path.
		if canOpen && r.Protocol != core.ProtocolTorrent && input.usable(r.Protocol) && !unverifiableHTTPStream(r, r.Protocol) {
			if r.Info.Title == "" && r.Name != "" {
				r.Info = releaseparse.Parse(r.Name)
			}
			candidates = append(candidates, feedPair{t: t, r: r})
		}
	}
	for _, accepted := range s.judge(core.WithLocalResponse(ctx), candidates, true) {
		if accepted {
			if err := s.openGate(ctx, input.gatePolicy, t.Key, searchEvidenceSource, input.now.Unix()); err != nil {
				s.log.Debug("availability search evidence could not be saved", "error", err)
			}
			break
		}
	}
	if recorded {
		select {
		case s.wake <- struct{}{}:
		default:
		}
	}
}

func (s *Service) seedCached(ctx context.Context) error {
	source, ok := s.d.Feeds.(interface {
		CachedReleases(context.Context) ([]core.Release, error)
	})
	if !ok {
		return nil
	}
	rs, err := source.CachedReleases(ctx)
	if err != nil {
		return err
	}
	if len(rs) == 0 {
		return nil
	}
	for i := range rs {
		rs[i].Info = releaseparse.Parse(rs[i].Name)
	}
	feeds := snapshotSources(s.d.Feeds.FeedSources())
	bySource := map[string][]core.Release{}
	for _, r := range rs {
		if f := feeds.origin(r); f.ID != "" {
			bySource[f.ID] = append(bySource[f.ID], r)
		}
	}
	for id, batch := range bySource {
		if err := s.retainFeed(ctx, feeds.byID[id], batch); err != nil {
			return err
		}
	}
	matches, err := s.d.Catalog.ReleaseMatches(ctx, rs)
	if err != nil {
		return err
	}
	// One local catalogue match pass, no search for the old library or missing items.
	for i, r := range rs {
		for _, t := range matches[i] {
			s.recordSearch(ctx, &t, []core.Release{r}, false)
		}
	}
	return ctx.Err()
}

// Preserve unmatched names as well: an episode may enter the local catalogue
// after its upload leaves the feed's first page. Matching later is indexed and
// local; it never fetches every episode of a show.
func (s *Service) retainFeed(ctx context.Context, f core.ReleaseFeed, rs []core.Release) error {
	defer s.clearVisibility()
	for _, r := range rs {
		if r.ID == "" {
			continue
		}
		if r.Info.Title == "" && r.Name != "" {
			r.Info = releaseparse.Parse(r.Name)
		}
		name := releaseparse.NormalizeTitle(r.Info.Title)
		if name == "" {
			continue
		}
		raw, err := s.encode(r)
		if err != nil {
			return err
		}
		_, err = s.db.ExecContext(ctx, `INSERT INTO availability_feed_items(id,source_id,generation,match_title,payload,seen_at,policy_digest) VALUES(?,?,?,?,?,?,?) ON CONFLICT(id,source_id) DO UPDATE SET generation=excluded.generation,match_title=excluded.match_title,payload=CASE WHEN availability_feed_items.policy_digest=excluded.policy_digest THEN availability_feed_items.payload ELSE excluded.payload END,seen_at=excluded.seen_at,policy_digest=excluded.policy_digest`, r.ID, f.ID, f.Generation, name, raw, s.now().Unix(), releasePolicyDigest(r))
		if err != nil {
			return err
		}
	}
	return nil
}

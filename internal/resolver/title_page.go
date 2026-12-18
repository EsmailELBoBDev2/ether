package resolver

import (
	"context"

	"github.com/braedonsaunders/ether/internal/core"
)

// TitlePageCopies ranks display candidates without running playback validation.
// Live search publishes through the same search cache as Play.
func (s *Service) TitlePageCopies(ctx context.Context, req core.ResolveRequest, searchAll bool) []core.ReleaseVariant {
	title := req.Title
	if title == nil || !title.IsReleased(s.now()) {
		return nil
	}
	ctx = core.WithCatalogViewer(ctx, req.User)
	var search core.SearchRequest
	var rows []core.Release
	if searchAll {
		ctx = core.WithCompleteDetailSearch(core.WithIndexerPurpose(ctx, core.IndexerPurposeDetail))
		search = s.searchRequest(ctx, title)
		search.UsenetOnly = usenetOnlyConfigured(s.resolverCfg())
		var err error
		rows, _, err = s.searchWithNumbering(ctx, &search, false)
		if err != nil || ctx.Err() != nil {
			return nil
		}
	} else {
		// Use the warming policy for both the resolver and its indexers.
		ctx = core.WithIndexerPurpose(ctx, core.IndexerPurposeWarmup)
		search = s.cachedSearchRequest(title)
		rows, _, _ = s.searchCached(ctx, search, false)
		rows = s.withVaultVersionSources(ctx, title, rows)
	}
	pinID := ""
	if pin, ok := s.PinFor(title.Key); ok {
		rows = withRelease(rows, pin.Release)
		pinID = pin.Release.ID
	}
	if choice := s.viewerTitleChoiceForResolve(req, nil); choice != nil {
		rows = withRelease(rows, choice.Release)
	}
	rows = s.menuLocalFiles(ctx, req, rows)
	dec := decideProfile(s.qualityCfg(), req.Client, req.User, titleTarget(title, s.membershipFor(ctx, title)))
	req.Client = dec.caps
	ranked, _, err := s.rankCandidatesLocal(forVersionMenu(ctx), req, search, dec.profile, rows, nil, pinID, true)
	if err != nil || ctx.Err() != nil {
		return nil
	}
	ranked = s.autoVersionCandidates(req.Client, dec.profile, clearIdentityVariants(ranked))
	ranked = s.routeSources(ranked, title, &Trace{})
	if len(ranked) == 0 {
		return nil
	}
	wanted := wantedAudio(dec.profile, req.User, s.catalogLanguage())
	if searchAll {
		auto, _ := s.slotAutoWithSource(req, ranked, s.viewerTitleChoiceForResolve(req, nil), s.viewerShowChoiceForResolve(req))
		if auto.ID == "" {
			return nil
		}
		return []core.ReleaseVariant{{Release: auto, Info: s.EstimateReleaseMedia(title, auto, wanted)}}
	}

	// A bulk cache check needs only known hashes. Unknown descriptors are
	// left for Play rather than being fetched from an indexer.
	const maxPageCopies = 8
	ranked = ranked[:min(maxPageCopies, len(ranked))]
	if preparer, ok := s.indexer.(sourcePreparer); ok {
		var torrents []core.Release
		for _, c := range ranked {
			if c.rel.Protocol == core.ProtocolTorrent && c.rel.InfoHash != "" {
				torrents = append(torrents, c.rel)
			}
		}
		if len(torrents) != 0 {
			preparer.PrepareSources(ctx, torrents)
		}
	}
	copies := make([]core.ReleaseVariant, 0, len(ranked))
	for _, c := range ranked {
		copies = append(copies, core.ReleaseVariant{Release: c.rel, Info: s.EstimateReleaseMedia(title, c.rel, wanted)})
	}
	return copies
}

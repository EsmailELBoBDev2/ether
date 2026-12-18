package resolver

import (
	"context"
	"slices"
	"time"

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
	dec := decideProfile(s.qualityCfg(), req.Client, req.User, titleTarget(title, s.membershipFor(ctx, title)))
	req.Client = dec.caps
	wanted := wantedAudio(dec.profile, req.User, s.catalogLanguage())
	var search core.SearchRequest
	var rows []core.Release
	if searchAll {
		ctx = core.WithCompleteDetailSearch(core.WithIndexerPurpose(ctx, core.IndexerPurposeDetail))
		search = s.searchRequest(ctx, title)
		search.UsenetOnly = usenetOnlyConfigured(s.resolverCfg())
		rows = s.searchTitlePage(withSeasonSplit(ctx, wanted, title), &search)
		if ctx.Err() != nil {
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
	choice := s.viewerTitleChoiceForResolve(req, nil)
	if choice != nil {
		rows = withRelease(rows, choice.Release)
	}
	rows = s.menuLocalFiles(ctx, req, rows)
	ranked, _, err := s.rankCandidatesLocal(forVersionMenu(ctx), req, search, dec.profile, rows, nil, pinID, true)
	if err != nil || ctx.Err() != nil {
		return nil
	}
	ranked = s.autoVersionCandidates(req.Client, dec.profile, clearIdentityVariants(ranked))
	ranked = s.routeSources(ranked, title, &Trace{})
	if len(ranked) == 0 {
		return nil
	}
	if searchAll {
		auto, _ := s.slotAutoWithSource(req, ranked, choice, s.viewerShowChoiceForResolve(req))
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

// Recent complete page answers take precedence over an older availability
// verdict. Beyond this window Play's normal freshness policy applies.
const titlePageSearchReuse = 2 * time.Minute

func (s *Service) titlePageSearchAnswer(req core.SearchRequest) (searchCacheEntry, bool) {
	entry, ok := s.searchEntryFor(req)
	return entry, ok && entry.titlePage && s.now().Before(entry.refreshed.Add(titlePageSearchReuse))
}

func (s *Service) searchTitlePage(ctx context.Context, req *core.SearchRequest) []core.Release {
	if entry, ok := s.titlePageSearchAnswer(*req); ok {
		*req = withSearchEnrichment(*req, entry.req)
		return slices.Clone(entry.results)
	}
	ctx, coverage := core.WithSearchCoverage(ctx)
	ctx, gather, _ := core.WithSearchGather(ctx)
	write := s.beginSearchWrite(*req)
	defer s.endSearchWrite(write)
	results, _, err := s.searchWithNumbering(ctx, req, false)
	if err != nil || ctx.Err() != nil {
		return nil
	}
	s.finishSearch(ctx, *req, results, gather)
	incomplete, gap := s.searchCoverage(coverage, results)
	if !incomplete && !gather.Incomplete() {
		// Publish the whole logical answer, including rows from episode
		// aliases or split seasons, under the same key Play reads.
		s.storeSearchCacheEntry(searchCacheEntry{
			req: *req, results: results, private: gather.PrivateHashes(), gapUntil: gap, titlePage: true,
		}, write)
	}
	return results
}

package resolver

import (
	"context"
	"slices"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/releaseparse"
	"github.com/braedonsaunders/ether/internal/vault"
)

// ReleaseChoices returns the uncurated set of eligible releases. The caller
// controls whether this request may start indexer work.
func (s *Service) ReleaseChoices(ctx context.Context, req core.ResolveRequest, live bool) ([]core.ReleaseVariant, error) {
	t := req.Title
	if t == nil || t.Key.IsPluginKey() || (t.Type != core.TypeMovie && t.Type != core.TypeEpisode) {
		return nil, nil
	}
	sreq := s.cachedSearchRequest(t)
	var results []core.Release
	entry, found := s.searchEntryFor(sreq)
	if found {
		results = slices.Clone(entry.results)
	}
	// known reports that the title's release set is known: its search has
	// completed. A Plex list then ranks every member (MenuRank); before
	// that only the members that lead the order whatever the search finds.
	known := found && entry.completeForVersionSlots()
	var searchErr error
	// Keep the previous results when a partial search or an unavailable
	// indexer does not return them again.
	if live {
		ctx = core.WithIndexerPurpose(core.WithoutLocalResponse(ctx), core.IndexerPurposeDetail)
		query := s.searchRequest(ctx, t)
		var fresh []core.Release
		// The detail budget only permits live indexer work on a fresh
		// search. The Plex handler rate-limits this explicit request.
		fresh, _, searchErr = s.searchWithNumbering(ctx, &query, true)
		if searchErr == nil {
			sreq = query
			results = append(fresh, novelReleases(fresh, results)...)
			known = true
		}
		s.observeReleaseSearch(context.WithValue(ctx, requestBookkeepingKey{}, true), t, results)
	}
	results = s.withVaultVersionSources(ctx, t, results)
	// members is the title's release set for a positional (Plex) list:
	// the completed search (with vault copies), the owner's pin and local
	// files, never the viewer's history.
	members := map[string]bool{}
	if known {
		for _, r := range results {
			members[r.ID] = true
		}
	}
	// The owner's pin, the viewer's remembered pick and the release being
	// resumed are always offered, and a bounded version list always lists
	// them (AlwaysListed): a pick the viewer made or is resuming must not
	// drop out because other copies became ready.
	var kept []core.Release
	pinID := ""
	if pin, ok := s.PinFor(t.Key); ok {
		results = withRelease(results, pin.Release)
		kept = append(kept, pin.Release)
		members[pin.Release.ID], pinID = true, pin.Release.ID
	}
	if vc := s.viewerTitleChoiceForResolve(req, nil); vc != nil {
		results = withRelease(results, vc.Release)
		kept = append(kept, vc.Release)
	}
	if played, ok := s.playedReleaseForSlots(req); ok {
		results = withRelease(results, played)
		kept = append(kept, played)
	}
	results = s.menuLocalFiles(ctx, req, results)
	for _, r := range results {
		if isNativeLocalFile(r) {
			members[r.ID] = true
		}
	}
	if len(results) == 0 {
		return nil, searchErr
	}
	choices, err := s.rankReleaseChoicesWithMembers(ctx, req, sreq, results, members, pinID, known)
	published := make([]core.Release, 0, len(choices))
	for i, choice := range choices {
		published = append(published, choice.Release)
		choices[i].AlwaysListed = slices.ContainsFunc(kept, func(r core.Release) bool { return sameReleaseFile(r, choice.Release) })
	}
	s.rememberReleases(t, published)
	return choices, err
}

func (s *Service) rankReleaseChoices(ctx context.Context, req core.ResolveRequest, sreq core.SearchRequest, results []core.Release) ([]core.ReleaseVariant, error) {
	return s.rankReleaseChoicesWithMembers(ctx, req, sreq, results, nil, "", false)
}

// rankReleaseChoicesWithMembers ranks the choices ready copies first, for
// the release list, and numbers each member of the title's release set by
// its place in the positional menu's stable order (MenuRank), for a Plex
// version list. known marks a fully known set.
func (s *Service) rankReleaseChoicesWithMembers(ctx context.Context, req core.ResolveRequest, sreq core.SearchRequest, results []core.Release, members map[string]bool, pinID string, known bool) ([]core.ReleaseVariant, error) {
	if len(results) == 0 {
		return nil, nil
	}
	ctx = withAlternateTVDBLookupBudget(ctx)
	dec := decideProfile(s.qualityCfg(), req.Client, req.User, titleTarget(req.Title, s.membershipFor(ctx, req.Title)))
	req.Client = dec.caps
	ranked, _, err := s.rankCandidatesLocal(forVersionMenu(ctx), req, sreq, dec.profile, results, nil, "", false)
	if err != nil {
		return nil, err
	}
	wanted := wantedAudio(dec.profile, req.User, s.catalogLanguage())
	videoOff, _ := s.transcodeSettingsFor(req.Client)
	var memberCands []candidate
	for _, c := range clearIdentityVariants(ranked) {
		if members[c.rel.ID] {
			memberCands = append(memberCands, c)
		}
	}
	menuRanks := stableMenuRanks(dec.profile, pinID, memberCands)
	var ready, other []core.ReleaseVariant
	ids := make([]string, 0, len(ranked))
	for _, candidate := range ranked {
		ids = append(ids, candidate.rel.ID)
	}
	verified := s.verifiedAmong(ctx, ids)
	seen := make(map[string]bool, len(ranked))
	for _, candidate := range clearIdentityVariants(ranked) {
		rel := candidate.rel
		if seen[rel.ID] || (videoOff && candidate.videoPenalty > 0) {
			continue
		}
		info := candidate.media
		if !releaseChoiceFits(req, dec.profile, rel, info) {
			continue
		}
		seen[rel.ID] = true
		if !candidate.videoProbed {
			info = estimateVariantInfo(req.Title, sizedForEpisode(rel), wanted)
		}
		availability, note := s.classifyVariantAvailabilityWithVerification(req.Title.Key, rel, false, true, func() bool {
			return verified[rel.ID]
		})
		// withVaultVersionSources only adds verified Usenet descriptors.
		if availability == core.VersionFetch && rel.Protocol == core.ProtocolUsenet && vault.KeyOf(rel) != "" {
			availability, note = core.VersionCached, ""
		}
		v := core.ReleaseVariant{ID: rel.ID, Label: releaseparse.VersionLabel(rel, rel.Size),
			Edition: rel.Info.Edition, Release: rel, Info: info, Availability: availability, AvailabilityNote: note,
			MenuRank: menuRanks[stableFileIdentity(rel)], MenuKnown: known, MenuRanked: true}
		if availability == core.VersionInstant || availability == core.VersionCached {
			ready = append(ready, v)
		} else {
			other = append(other, v)
		}
	}
	return append(ready, other...), nil
}

// CheckReleaseChoice checks a previously listed release against current
// policy. A fresh probe can reveal that the actual file exceeds its label.
func (s *Service) CheckReleaseChoice(ctx context.Context, req core.ResolveRequest, release core.Release, actual core.MediaInfo) error {
	dec := decideProfile(s.qualityCfg(), req.Client, req.User, titleTarget(req.Title, s.membershipFor(ctx, req.Title)))
	req.Client = dec.caps
	if !releaseChoiceFits(req, dec.profile, release, actual) {
		return core.ErrVersionUnavailable
	}
	sreq := s.cachedSearchRequest(req.Title)
	results, _ := s.peekSearchCacheFor(sreq)
	results = withRelease(results, release)
	if isNativeLocalFile(release) {
		results = s.menuLocalFiles(ctx, req, results)
	}
	choices, err := s.rankReleaseChoices(ctx, req, sreq, results)
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(choices, func(v core.ReleaseVariant) bool {
		return v.ID == release.ID && v.Availability != core.VersionUnavailable
	}) {
		return core.ErrVersionUnavailable
	}
	return nil
}

func releaseChoiceFits(req core.ResolveRequest, profile core.QualityProfile, rel core.Release, info core.MediaInfo) bool {
	if releaseAboveProfile(rel, req.Title, profile, false) {
		return false
	}
	if video := info.Video(); !info.Estimated && video != nil {
		rel.Info.Height = core.ResolutionTier(video.Width, video.Height)
		rel.Info.DolbyVision = video.DolbyVision
		rel.Info.HDR10 = video.ColorTransfer == "smpte2084"
	}
	return !releaseAboveProfile(rel, req.Title, profile, false) &&
		(req.Client.QualityRuleMaxHeight <= 0 || rel.Info.Height <= req.Client.QualityRuleMaxHeight)
}

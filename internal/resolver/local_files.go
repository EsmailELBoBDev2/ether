package resolver

import (
	"context"
	"slices"

	"github.com/braedonsaunders/ether/internal/core"
)

// resolveLocalFileFirst checks local sources before Auto can reuse a fetched
// release or return early from discovery. Admission still opens and probes the
// file in playback, where a failed candidate can fall back to another source.
func (s *Service) resolveLocalFileFirst(ctx context.Context, req core.ResolveRequest, search core.SearchRequest, profile core.QualityProfile, arr []core.Release, trace *Trace) *core.Resolution {
	files := slices.Clone(arr)
	cached, _ := s.peekSearchCacheFor(search)
	for _, r := range expandReleaseFallbacks(cached) {
		if r.GrantedLocalFile() {
			files = withRelease(files, r)
		}
	}
	// Do not wait on plugin discovery when a check of a mapped file or
	// a known folder result already found a usable source.
	if res := s.admitLocalFiles(ctx, req, search, profile, files, trace); res != nil {
		return res
	}
	if folders, ok := s.indexer.(interface {
		LocalFileReleases(context.Context, core.SearchRequest) []core.Release
	}); ok && ctx.Err() == nil {
		return s.admitLocalFiles(ctx, req, search, profile, folders.LocalFileReleases(ctx, search), trace)
	}
	return nil
}

func (s *Service) admitLocalFiles(ctx context.Context, req core.ResolveRequest, search core.SearchRequest, profile core.QualityProfile, files []core.Release, trace *Trace) *core.Resolution {
	if len(files) == 0 {
		return nil
	}
	files = slices.DeleteFunc(s.normalizeSearchResults(search, files), func(r core.Release) bool {
		return !r.GrantedLocalFile()
	})
	ranked, _, err := s.rankCandidatesLocal(ctx, req, search, profile, files, trace, "", false)
	if err != nil {
		return nil
	}
	ranked = slices.DeleteFunc(ranked, func(c candidate) bool { return !c.localFirst })
	// Keep the rest of the local choices available if opening the first fails.
	for i, c := range ranked {
		winner, payload, err := s.validateCandidates(ctx, ranked[i:i+1], trace, 1)
		if err == nil && winner == 0 {
			s.rememberReleases(req.Title, []core.Release{c.rel})
			return s.acceptResolution(ctx, req.Title.Key, ranked, i, payload, trace)
		}
		if ctx.Err() != nil {
			break
		}
	}
	return nil
}

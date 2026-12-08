package resolver

import (
	"context"
	"slices"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
)

const localFileAdmissionTimeout = 500 * time.Millisecond

// MayHaveLocalFile reports without running plugin searches or filesystem I/O
// whether req.Title may have a reachable local or Arr file.
func (s *Service) MayHaveLocalFile(ctx context.Context, req core.ResolveRequest) bool {
	if req.Title == nil || s.indexer == nil {
		return false
	}
	return s.mayHaveLocalFileFor(ctx, s.searchRequest(ctx, req.Title))
}

func (s *Service) mayHaveLocalFileFor(ctx context.Context, search core.SearchRequest) bool {
	if s.indexer == nil {
		return false
	}
	if presence, ok := s.indexer.(core.LocalFilePresence); ok {
		return presence.MayHaveLocalFile(ctx, search)
	}
	_, hasFolders := s.indexer.(core.LocalFileIndexer)
	_, hasArrFiles := s.indexer.(core.ArrFileIndexer)
	return hasFolders || hasArrFiles
}

// resolveLocalFileFirst checks local sources before Auto can reuse a fetched
// release or return early from discovery. Admission is bounded by a short
// deadline so an unreachable or slow file falls back to fetched releases
// immediately without stalling playback start.
func (s *Service) resolveLocalFileFirst(ctx context.Context, req core.ResolveRequest, search core.SearchRequest, profile core.QualityProfile, arr []core.Release, trace *Trace) (*core.Resolution, bool, []string) {
	localCtx, cancel := context.WithTimeout(ctx, localFileAdmissionTimeout)
	defer cancel()

	files := slices.Clone(arr)
	cached, _ := s.peekSearchCacheFor(search)
	for _, r := range expandReleaseFallbacks(cached) {
		if r.GrantedLocalFile() {
			files = withRelease(files, r)
		}
	}
	var failed []string
	// Do not wait on plugin discovery when a check of a mapped file or
	// a known folder result already found a usable source.
	if res, tried := s.admitLocalFiles(localCtx, req, search, profile, files, trace); res != nil {
		return res, true, tried
	} else {
		failed = append(failed, tried...)
	}
	if ctx.Err() != nil || localCtx.Err() != nil {
		return nil, true, failed
	}
	if folders, ok := s.indexer.(core.LocalFileIndexer); ok {
		releases, complete := folders.LocalFileReleases(localCtx, search)
		if res, tried := s.admitLocalFiles(localCtx, req, search, profile, releases, trace); res != nil {
			return res, true, append(failed, tried...)
		} else {
			failed = append(failed, tried...)
		}
		if localCtx.Err() != nil {
			return nil, true, failed
		}
		return nil, complete, failed
	}
	return nil, true, failed
}

func (s *Service) admitLocalFiles(ctx context.Context, req core.ResolveRequest, search core.SearchRequest, profile core.QualityProfile, files []core.Release, trace *Trace) (*core.Resolution, []string) {
	if len(files) == 0 || ctx.Err() != nil {
		return nil, nil
	}
	files = slices.DeleteFunc(s.normalizeSearchResults(search, files), func(r core.Release) bool {
		return !r.GrantedLocalFile()
	})
	ranked, _, err := s.rankCandidatesLocal(ctx, req, search, profile, files, trace, "", false)
	if err != nil {
		return nil, nil
	}
	ranked = slices.DeleteFunc(ranked, func(c candidate) bool { return !c.localFirst })
	var failed []string
	// Keep the rest of the local choices available if opening the first fails.
	for i, c := range ranked {
		winner, payload, err := s.validateCandidates(ctx, ranked[i:i+1], trace, 1)
		if err == nil && winner == 0 {
			s.rememberReleases(req.Title, []core.Release{c.rel})
			return s.acceptResolution(ctx, req.Title.Key, ranked, i, payload, trace), failed
		}
		failed = append(failed, c.rel.ID)
		if ctx.Err() != nil {
			for _, rest := range ranked[i+1:] {
				failed = append(failed, rest.rel.ID)
			}
			break
		}
	}
	return nil, failed
}

package resolver

import (
	"context"
	"slices"
	"strings"
	"sync"

	"github.com/braedonsaunders/ether/internal/animemap"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/releaseparse"
)

type animeNameOwner struct {
	name   string
	target bool
	other  bool
	shared bool
}

// Index whole names by owner. A name used by both the target and a sibling
// proves the show, but cannot distinguish which entry supplied the numbering.
func animeTitleSpan(entries, targets []animemap.Entry, base, opening []string) func(string) (int, bool, string) {
	owners := map[string]animeNameOwner{}
	for _, e := range entries {
		isTarget := slices.ContainsFunc(targets, func(t animemap.Entry) bool {
			return e.Season == t.Season && e.Offset == t.Offset && e.Kind == t.Kind && sharedID(e.IDs, t.IDs)
		})
		for _, name := range e.Names {
			key := releaseparse.NormalizeTitle(name)
			if key == "" || releaseparse.TitleTooGeneric(name) || isGenericSeasonLabel("season "+identityWords(name)) {
				continue
			}
			owner := owners[key]
			owner.name = name
			owner.target = owner.target || isTarget
			owner.other = owner.other || !isTarget
			// An unmapped season or offset cannot establish a TV span.
			owner.shared = owner.shared || episodic(e) && (e.Season < 0 || e.Offset < 0)
			owners[key] = owner
		}
	}
	for _, name := range slices.Concat(base, opening) {
		key := releaseparse.NormalizeTitle(name)
		owner := owners[key]
		owner.shared = true
		owners[key] = owner
	}
	return func(name string) (int, bool, string) {
		owner := owners[releaseparse.NormalizeTitle(name)]
		if owner.other && !owner.target && !owner.shared {
			return 0, false, owner.name
		}
		return targets[0].Offset, owner.target && !owner.other && !owner.shared, ""
	}
}

func (s *Service) animeHashMatcher(entries, targets []animemap.Entry) func(context.Context, string) (bool, bool) {
	ids := make(map[int64]bool)
	for _, e := range entries {
		if id := e.IDs[animemap.AniList]; id > 0 {
			ids[id] = false
		}
	}
	for _, e := range targets {
		if id := e.IDs[animemap.AniList]; id > 0 {
			ids[id] = true
		}
	}
	if len(ids) == 0 {
		return nil
	}
	var mu sync.Mutex
	var hashes map[string]bool
	return func(ctx context.Context, hash string) (bool, bool) {
		mu.Lock()
		defer mu.Unlock()
		if hashes == nil {
			loaded := make(map[string]bool)
			now := s.now()
			for id, target := range ids {
				entry := s.cachedSeaDexEntry(ctx, id, now)
				if entry == nil {
					continue
				}
				for h := range entry.bestHashes {
					loaded[h] = loaded[h] || target
				}
				for h := range entry.altHashes {
					loaded[h] = loaded[h] || target
				}
			}
			if ctx.Err() != nil {
				return false, false
			}
			hashes = loaded
		}
		target, found := hashes[hash]
		return target, found && !target
	}
}

type animeReleaseIdentity struct {
	info     core.ReleaseInfo
	title    string
	match    bool
	sibling  string
	extra    bool
	hash     bool
	packFile int
}

func identifyAnimeRelease(ctx context.Context, rel core.Release, req core.SearchRequest) animeReleaseIdentity {
	out := animeReleaseIdentity{info: rel.Info}
	names := req.AnimeNames()
	if names == nil {
		return out
	}
	if names.Hash != nil && ctx != nil {
		if hash := releaseHashForSeaDex(rel); hash != "" {
			var foreign bool
			out.hash, foreign = names.Hash(ctx, hash)
			if foreign {
				out.sibling = "SeaDex"
				return out
			}
		}
	}
	out.match, out.sibling = names.Match(rel.Info, req)
	stem := rel.Info.Title
	check := func(info core.ReleaseInfo) {
		if _, foreign := names.Match(info, req); foreign != "" {
			out.sibling = foreign
		}
	}
	// The shared parser may have chosen the file name over the torrent
	// title, or consumed a title suffix such as "Part 2" as numbering.
	for _, raw := range []string{rel.Name, rel.TorrentName, rel.FileName} {
		if raw == "" {
			continue
		}
		if raw != rel.Name || rel.FileName != "" || rel.TorrentName != "" {
			check(releaseparse.Parse(raw))
		}
		info, found, extra := readAnimeEpisode(raw, func(title string) bool {
			if _, target, foreign := names.Span(title); target || foreign != "" {
				return true
			}
			ok, _ := names.Match(core.ReleaseInfo{Title: title}, req)
			return ok
		})
		if extra {
			out.extra = true
		}
		if !found {
			continue
		}
		check(info)
		_, target, _ := names.Span(info.Title)
		if target {
			stem = info.Title
		}
		if raw == rel.Name && (!out.match || !animeHasNumber(out.info)) {
			if match, _ := names.Match(info, req); match {
				out.match, out.info.Title = true, info.Title
				if !animeHasNumber(out.info) {
					out.info.Seasons, out.info.Episodes = info.Seasons, info.Episodes
					out.info.AbsoluteEpisodes, out.info.FullSeason = info.AbsoluteEpisodes, info.FullSeason
				}
				stem = info.Title
			}
		}
	}
	if out.hash {
		out.match, out.sibling = true, ""
	}
	if out.match {
		out.title = stem
	}
	offset, target, _ := names.Span(stem)
	if out.match && target {
		out.applyAnimeOffset(req, offset)
	}
	if out.match && out.info.FullSeason && len(out.info.Seasons) == 0 && len(out.info.Episodes) > 0 {
		// A bare batch range may count across the whole show. Let a
		// verified absolute coordinate select its file.
		if out.packFile == 0 && !slices.Contains(out.info.Episodes, req.Episode) &&
			req.AbsoluteEpisode > 0 && slices.Contains(out.info.Episodes, req.AbsoluteEpisode) {
			out.packFile = req.AbsoluteEpisode
		}
	}
	return out
}

func animeHasNumber(info core.ReleaseInfo) bool {
	return len(info.Episodes)+len(info.AbsoluteEpisodes) > 0 || info.FullSeason || info.AirDate != ""
}

// A distinctive entry name permits local numbering when the release gives
// no explicit season. Keep canonical or verified absolute numbering when it
// already covers the episode. Explicit S/E labels use the normal matcher.
func (a *animeReleaseIdentity) applyAnimeOffset(req core.SearchRequest, offset int) {
	i := &a.info
	if len(i.Seasons) != 0 || i.Cour > 0 {
		return
	}
	local := req.Episode - offset
	if local <= 0 {
		return
	}
	if i.FullSeason {
		if len(i.Episodes) > 0 && !slices.Contains(i.Episodes, req.Episode) &&
			(req.AbsoluteEpisode <= 0 || !slices.Contains(i.Episodes, req.AbsoluteEpisode)) && slices.Contains(i.Episodes, local) {
			a.packFile = local
		}
		return
	}
	if episodeMatchesRequest(*i, req) ||
		(!slices.Contains(i.Episodes, local) && !slices.Contains(i.AbsoluteEpisodes, local)) {
		return
	}
	i.Seasons, i.Episodes, i.AbsoluteEpisodes = []int{req.Season}, []int{req.Episode}, nil
}

func animeTitleStem(raw string) string {
	raw = strings.TrimSpace(raw)
	for strings.HasPrefix(raw, "[") {
		end := strings.IndexByte(raw, ']')
		if end < 0 {
			break
		}
		raw = strings.TrimSpace(raw[end+1:])
	}
	return raw
}

func (a animeReleaseIdentity) targetRelease(rel core.Release, req core.SearchRequest) core.Release {
	if a.packFile == 0 {
		return withSeasonShowTitle(withTarget(rel, req), req, a.title)
	}
	// Ask the standard target builder for the canonical pack identity.
	// Its range check normally sees season numbers rather than local numbers.
	rel.Info.Seasons, rel.Info.Episodes = []int{req.Season}, []int{req.Episode}
	rel = withTarget(rel, req)
	rel.Info = a.info
	if rel.Target != nil {
		target := *rel.Target
		target.Season, target.Episode = req.Season, a.packFile
		target.CanonicalSeason, target.CanonicalEpisode = req.Season, req.Episode
		target.Cour, target.CourEpisode, target.AbsoluteEpisode = 0, 0, 0
		target.Aliases = nil
		rel.Target = &target
		if target.PackID != "" {
			rel.ID = core.TargetReleaseID(target.PackID, target)
		}
	}
	return withSeasonShowTitle(rel, req, a.title)
}

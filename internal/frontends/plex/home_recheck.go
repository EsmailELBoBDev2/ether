package plex

import (
	"context"
	"maps"
	"net/http"
	"slices"
	"strings"
	"unicode"

	"github.com/braedonsaunders/ether/internal/frontend"
	"github.com/braedonsaunders/ether/internal/frontend/kit/reqmemo"
	"github.com/braedonsaunders/ether/internal/frontends/plex/model"
)

// A viewer with limits may lose a title with any change to any title, release or
// library, and on a server at work there is one every few seconds. Their Home is
// not built again for that: the titles it shows are asked for once more, all in
// one batch, with the limits and the libraries that hold now. If they may see all
// of them, it is still theirs.

// homeShows is what a screen shows that somebody may not be allowed to see.
type homeShows struct {
	titles      []frontend.RatingKey
	named       []frontend.RatingKey          // those of titles that a row's name may tell
	collections map[frontend.RatingKey]string // their own names, which a row need not have
	live        []homeAiring
	// unknown: something on it cannot be told, such as a row whose name was
	// written by an AI model.
	unknown bool
	// collected is set once all of this is filled in. Nothing is known without it.
	collected bool
}

// homeAiring is a Live TV card: a channel, and when what it shows began (0 when it
// has no guide).
type homeAiring struct {
	channel string
	start   int64
}

// keysOf finds the titles and collections that an identifier or a path names. Only
// a whole part counts: a token in a link can have as many digits in a row.
func keysOf(of string) (keys []frontend.RatingKey) {
	path, _, _ := strings.Cut(of, "?")
	for _, part := range strings.FieldsFunc(path, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }) {
		if key, err := frontend.ParseRatingKey(part); err == nil {
			keys = append(keys, key)
		}
	}
	return keys
}

// isTitleKey tells titles from collections, playlists and channels.
func isTitleKey(key frontend.RatingKey) bool {
	switch key.Kind() {
	case frontend.KindMovie, frontend.KindShow, frontend.KindSeason, frontend.KindEpisode, frontend.KindLocal:
		return true
	}
	return false
}

func (h *homeShows) add(key frontend.RatingKey) {
	switch kind := key.Kind(); {
	case key == 0:
	case kind == frontend.KindCollection || kind == frontend.KindSmart:
		if h.collections == nil {
			h.collections = map[frontend.RatingKey]string{}
		}
		h.collections[key] = ""
	case kind == frontend.KindPlaylist: // the viewer's own
	case !isTitleKey(key):
		h.unknown = true
	case !slices.Contains(h.titles, key):
		h.titles = append(h.titles, key)
	}
}

func (s *Server) liveHomeRow(row model.Hub) bool {
	return strings.HasPrefix(row.Context, "hub.livetv.") || strings.HasPrefix(row.Key, liveProviderPath) || row.HubIdentifier == liveHomeHubID
}

// homeRowShows lists what one row shows: its cards, the shows of its episodes, the
// collection it comes from and the titles its name may tell ("Because You Watched
// …"). The identifier of such a row has their keys.
func (s *Server) homeRowShows(row model.Hub, source frontend.Hub) (shows homeShows) {
	if s.liveHomeRow(row) {
		for _, item := range row.Metadata {
			shows.unknown = shows.unknown || item.LiveChannel == ""
			shows.live = append(shows.live, homeAiring{item.LiveChannel, item.LiveStart})
		}
		return shows
	}
	shows.unknown = strings.Contains(row.HubIdentifier, "llm.") || strings.Contains(source.ID, "llm.")
	shows.add(source.Key)
	for _, of := range []string{row.HubIdentifier, source.ID, row.Key} {
		for _, key := range keysOf(of) {
			shows.add(key)
		}
	}
	shows.named = slices.Clone(shows.titles)
	for _, item := range row.Metadata {
		if item.Type == "playlist" {
			continue // the viewer's own
		}
		key, err := frontend.ParseRatingKey(item.RatingKey)
		if err != nil {
			shows.unknown = true
			continue
		}
		shows.add(key)
		for _, parent := range []string{item.ParentRatingKey, item.GrandparentRatingKey} {
			if key, err := frontend.ParseRatingKey(parent); err == nil {
				shows.add(key)
			}
		}
	}
	shows.unknown = shows.unknown || len(row.Directory) > 0
	return shows
}

func (s *Server) homeScreenShows(mc *model.MediaContainer, served map[string]frontend.Hub) (all homeShows) {
	seen := map[frontend.RatingKey]bool{}
	for _, row := range mc.Hub {
		shows := s.homeRowShows(row, served[row.HubIdentifier])
		all.live, all.unknown = append(all.live, shows.live...), all.unknown || shows.unknown
		for _, key := range shows.titles {
			if !seen[key] {
				seen[key] = true
				all.titles = append(all.titles, key)
			}
		}
		for key := range shows.collections {
			all.add(key)
		}
	}
	return all
}

// collectHomeShows lists what a finished screen shows, for stillAllowed.
func (s *Server) collectHomeShows(ctx context.Context, u *frontend.User, mc *model.MediaContainer, served map[string]frontend.Hub) homeShows {
	shows := s.homeScreenShows(mc, served)
	for key := range shows.collections {
		c, err := s.collectionRaw(ctx, u, key)
		if err != nil || c == nil {
			shows.unknown = true
			continue
		}
		shows.collections[key] = c.Title
	}
	shows.collected = true
	return shows
}

// stillAllowed returns a stored screen for a viewer with limits, though titles
// changed since, or nil when it is not theirs any more. now was read before, so a
// change during the check is seen by the next request. What is over on Live TV
// is left out.
//
// Other requests change the entry meanwhile, under the lock of the cache. Only
// what never changes once it is published is read here, and what is new returned.
func (s *Server) stillAllowed(r *http.Request, pr *Request, e *homeEntry, now homeStamp) *homeScreen {
	ctx := r.Context()
	if now.titles == "" || e.hard.titles == now.titles || e.hard.rights != now.rights || e.partial || e.outcome != homeComplete || !e.shows.collected || e.shows.unknown ||
		slices.ContainsFunc(changedHomeInputs(e.hard, now, e.pluginItems), func(name string) bool {
			return name != "titles" && name != "policy" && name != "withdrawn" && !slices.Contains(sharedHomeInputs, name)
		}) {
		return nil
	}
	ctx = reqmemo.With(reqmemo.Detach(ctx))
	allowed, err := s.allowedHomeTitles(ctx, pr, e.shows.titles)
	if err != nil {
		s.log.DebugContext(ctx, "stored Plex Home could not be checked", "err", err)
		return nil
	}
	if at := slices.IndexFunc(e.shows.titles, func(key frontend.RatingKey) bool { return !allowed[key] }); at >= 0 {
		s.log.DebugContext(ctx, "stored Plex Home shows a title that is not theirs now", "key", e.shows.titles[at])
		return nil
	}
	if !s.allowedCollections(ctx, pr.User, e.shows.collections) {
		return nil
	}
	over, ok := s.airingsOver(ctx, pr.User, e.shows.live)
	if !ok {
		return nil
	}
	if len(over) > 0 {
		return s.leaveOutAirings(r, e, over)
	}
	return &homeScreen{body: e.body, gz: e.gz, mc: e.mc, shows: e.shows}
}

// homeScreen is the part of a stored screen that a check can replace.
type homeScreen struct {
	body, gz []byte
	mc       *model.MediaContainer
	shows    homeShows
}

// leaveOutAirings returns a finished screen without cards of its Live TV rows,
// or nil when there is nothing left to give.
func (s *Server) leaveOutAirings(r *http.Request, e *homeEntry, over []homeAiring) *homeScreen {
	if e.mc == nil {
		return nil
	}
	e.cutting.Lock() // encoding writes to what the screens share
	defer e.cutting.Unlock()
	mc := *e.mc
	mc.Hub = nil
	for _, row := range e.mc.Hub {
		if s.liveHomeRow(row) {
			kept := slices.DeleteFunc(slices.Clone(row.Metadata), func(item model.Metadata) bool {
				return slices.Contains(over, homeAiring{item.LiveChannel, item.LiveStart})
			})
			if len(kept) == 0 {
				continue
			}
			if row.TotalSize != nil {
				row.TotalSize = model.Ptr(max(*row.TotalSize-len(row.Metadata)+len(kept), len(kept)))
			}
			row.Metadata, row.Size = kept, len(kept)
		}
		mc.Hub = append(mc.Hub, row)
	}
	if len(mc.Hub) == 0 {
		return nil
	}
	if mc.Size == len(e.mc.Hub) {
		mc.Size = len(mc.Hub)
	}
	body, err := s.encodeResponse(r, &mc)
	if err != nil {
		return nil
	}
	shows := e.shows
	shows.live = slices.DeleteFunc(slices.Clone(shows.live), func(airing homeAiring) bool { return slices.Contains(over, airing) })
	return &homeScreen{body: body, gz: gzipBody(body), mc: &mc, shows: shows}
}

// airingsOver returns the airings that are over, or that the viewer may not see
// with the limits that hold now. ok is false when that cannot be told.
func (s *Server) airingsOver(ctx context.Context, u *frontend.User, airings []homeAiring) (over []homeAiring, ok bool) {
	if len(airings) == 0 {
		return nil, true
	}
	source, ok := s.svc().liveTV.(frontend.LiveOnNow)
	if !ok || !s.liveTVEnabled() {
		return nil, false
	}
	var ids []string
	for _, airing := range airings {
		if !slices.Contains(ids, airing.channel) {
			ids = append(ids, airing.channel)
		}
	}
	channels, programmes, err := source.LiveOnNow(ctx, u, s.now(), ids)
	if err != nil {
		return nil, false
	}
	on := map[string]int64{}
	for _, c := range channels {
		on[c.ID] = 0
	}
	for _, p := range programmes {
		if now := s.now(); p.ID != "" && !p.Start.After(now) && p.End.After(now) {
			on[p.ChannelID] = p.Start.Unix()
		}
	}
	for _, airing := range airings {
		if start, theirs := on[airing.channel]; !theirs || start != airing.start {
			over = append(over, airing)
		}
	}
	return over, true
}

// allowedCollections reports whether the viewer may see all collections, and
// they still have the names they had.
func (s *Server) allowedCollections(ctx context.Context, u *frontend.User, collections map[frontend.RatingKey]string) bool {
	if len(collections) == 0 {
		return true
	}
	vis := s.visibilityCtx(ctx)
	labels, _ := s.policy().(interface {
		CollectionsExcludedByShareLabels(context.Context, *frontend.User, frontend.MediaType, []int64) (map[int64]bool, error)
	})
	for key, name := range collections {
		c, err := s.collectionRaw(ctx, u, key)
		if err != nil || c == nil || c.Title != name || !vis.CollectionAllowed(u, c) {
			return false
		}
		if labels != nil && key.Kind() == frontend.KindSmart {
			excluded, err := labels.CollectionsExcludedByShareLabels(ctx, u, c.Type, []int64{key.TMDB()})
			if err != nil || excluded[key.TMDB()] {
				return false
			}
		}
	}
	return true
}

// allowedHomeTitles reads titles again, with the limits that hold now, and
// returns those the viewer may see.
func (s *Server) allowedHomeTitles(ctx context.Context, pr *Request, keys []frontend.RatingKey) (map[frontend.RatingKey]bool, error) {
	ctx = withStoredPolicy(s.exp().NoProviderWait(ctx)) // as while it was built
	allowed := make(map[frontend.RatingKey]bool, len(keys))
	var stored, plugin []frontend.RatingKey
	for _, key := range keys {
		if s.isExpKindKey(key) {
			plugin = append(plugin, key)
		} else {
			stored = append(stored, key)
		}
	}
	if len(stored) > 0 {
		reader, ok := s.catalog().(frontend.CachedTitleBatchReader)
		if !ok {
			return nil, frontend.ErrNotAvailable
		}
		rows, err := reader.CachedGetMany(ctx, stored)
		if err != nil {
			return nil, err
		}
		// That read leaves out what has a file of its own but no release yet.
		// The check below still asks whether this viewer may see it.
		if owned, ok := s.catalog().(frontend.SessionTitleCatalog); ok && len(rows) < len(stored) {
			more, err := owned.SessionTitles(ctx, slices.DeleteFunc(slices.Clone(stored), func(key frontend.RatingKey) bool {
				_, found := rows[key]
				return found
			}))
			if err != nil {
				return nil, err
			}
			rows = maps.Clone(rows)
			maps.Copy(rows, more)
		}
		keys := slices.Collect(maps.Keys(rows))
		titles := make([]frontend.Title, len(keys))
		for i, key := range keys {
			titles[i] = rows[key] // a merged title answers under the key asked for
		}
		ctx := s.withSeriesRows(s.withRatingBatch(ctx, pr.User, titles), pr.User, titles)
		ctx = s.visibilityCtx(ctx).PrepareTitles(ctx, pr.User, titles)
		for i, key := range keys {
			allowed[key] = s.playableTitle(ctx, pr.User, &titles[i])
		}
	}
	if len(plugin) > 0 {
		reader, ok := s.exp().(frontend.TitleBatchReader)
		if !ok {
			return nil, frontend.ErrNotAvailable
		}
		titles, err := reader.BatchTitles(ctx, pr.User, plugin)
		if err != nil {
			return nil, err
		}
		for i := range titles {
			allowed[titles[i].Key] = s.canSeePluginTitle(ctx, pr.User, &titles[i])
		}
	}
	return allowed, nil
}

// dropForbiddenNames takes out the rows that are named after a title the viewer
// may not see, such as a show they watched while they still had its library.
func (s *Server) dropForbiddenNames(ctx context.Context, pr *Request, mc *model.MediaContainer, served map[string]frontend.Hub) error {
	var named []frontend.RatingKey
	for _, hub := range mc.Hub {
		named = append(named, s.homeRowShows(hub, served[hub.HubIdentifier]).named...)
	}
	if len(named) == 0 {
		return nil
	}
	allowed, err := s.allowedHomeTitles(ctx, pr, named)
	if err != nil {
		return err
	}
	s.dropRowsNamed(mc, served, allowed)
	return ctx.Err()
}

func (s *Server) dropRowsNamed(mc *model.MediaContainer, served map[string]frontend.Hub, allowed map[frontend.RatingKey]bool) {
	all := len(mc.Hub)
	mc.Hub = slices.DeleteFunc(mc.Hub, func(hub model.Hub) bool {
		return slices.ContainsFunc(s.homeRowShows(hub, served[hub.HubIdentifier]).named, func(key frontend.RatingKey) bool { return !allowed[key] })
	})
	if mc.Size == all {
		mc.Size = len(mc.Hub)
	}
}

// dropForbiddenTitles takes out of a finished screen what the viewer may not see
// now: cards, and rows that are named after such a title.
func (s *Server) dropForbiddenTitles(ctx context.Context, pr *Request, mc *model.MediaContainer, served map[string]frontend.Hub) error {
	allowed, err := s.allowedHomeTitles(ctx, pr, s.homeScreenShows(mc, served).titles)
	if err != nil {
		return err
	}
	s.dropRowsNamed(mc, served, allowed)
	hubs := mc.Hub[:0]
	for _, hub := range mc.Hub {
		kept := slices.DeleteFunc(slices.Clone(hub.Metadata), func(item model.Metadata) bool {
			key, err := frontend.ParseRatingKey(item.RatingKey)
			judged, known := allowed[key]
			return err == nil && isTitleKey(key) && (!known || !judged)
		})
		if gone := len(hub.Metadata) - len(kept); gone > 0 {
			if len(kept) == 0 {
				continue
			}
			hub.Metadata, hub.Size = kept, len(kept)
			if hub.TotalSize != nil {
				hub.TotalSize = model.Ptr(max(*hub.TotalSize-gone, len(kept)))
			}
		}
		hubs = append(hubs, hub)
	}
	if mc.Size == len(mc.Hub) {
		mc.Size = len(hubs)
	}
	mc.Hub = hubs
	return ctx.Err()
}

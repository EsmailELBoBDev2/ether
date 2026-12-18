package plex

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/braedonsaunders/ether/internal/frontend"
	"github.com/braedonsaunders/ether/internal/frontends/plex/model"
)

const (
	titlePageDelay      = 2 * time.Second
	titlePageSearchGap  = 10 * time.Second
	titlePageFactsTTL   = 5 * time.Minute
	titlePageMissTTL    = 30 * time.Second
	maxTitlePageDevices = 1024
)

type titlePageSource interface {
	LookupTitlePage(context.Context, frontend.ResolveRequest, bool) (frontend.MediaInfo, bool)
}

type titlePageDevice struct {
	viewer int64
	device string
}

type titlePageLookup struct {
	title     frontend.RatingKey
	searchAll bool
	cancel    context.CancelFunc
	expires   time.Time
	info      frontend.MediaInfo
}

type titlePageLookups struct {
	mu         sync.Mutex
	pages      map[titlePageDevice]*titlePageLookup
	nextSearch map[int64]time.Time
	// Tests can advance the debounce without waiting for a wall-clock timer.
	wait func(context.Context, time.Duration) bool
}

func waitForTitlePage(ctx context.Context, delay time.Duration) bool {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return ctx.Err() == nil
	}
}

func titlePageClient(pr *Request) bool {
	if pr == nil || pr.User == nil || pr.User.ID <= 0 || pr.Capability || pr.wireIdentity().ClientID == "" || libraryToolClient(pr) {
		return false
	}
	official := func(name string) bool {
		switch strings.ToLower(strings.TrimSpace(name)) {
		case "plex for android", "plex for android (mobile)", "plex for android (tv)", "plex for fire tv",
			"plex for ios", "plex for apple tv", "plex for roku", "plex for lg", "plex for samsung",
			"plex for smart tvs", "plex for vizio", "plex for xbox", "plex for playstation",
			"plex web", "plex for windows", "plex for mac", "plex for linux", "plex htpc":
			return true
		}
		return false
	}
	product := pr.wireIdentity().Product
	native := official(product) || strings.EqualFold(strings.TrimSpace(product), "Plex") && plexMobileOrTVBedrockClient(pr)
	return native && (pr.AppName == "" || strings.EqualFold(strings.TrimSpace(pr.AppName), "Plex") || official(pr.AppName))
}

func titlePageOpen(r *http.Request, pr *Request, q url.Values) bool {
	return r.Method == http.MethodGet && !pr.HasPage && !pr.excludeMedia && titlePageClient(pr) &&
		(metadataOptionOn(q.Get("includeExtras")) || metadataOptionOn(q.Get("includeRelated")))
}

func titlePageDeviceFor(pr *Request) titlePageDevice {
	return titlePageDevice{viewer: pr.User.ID, device: pr.wireIdentity().ClientID}
}

func (s *Server) scheduleTitlePage(pr *Request, t *frontend.Title, lookup bool) {
	source, ok := s.svc().variants.(titlePageSource)
	if !ok {
		return
	}
	device := titlePageDeviceFor(pr)
	searchAll := s.cfg().Resolver.SearchAllOnTitleOpen
	state := &s.titlePages
	now := s.now()
	state.mu.Lock()
	if prev := state.pages[device]; prev != nil {
		if lookup && prev.title == t.Key && prev.searchAll == searchAll &&
			(prev.expires.IsZero() || now.Before(prev.expires)) {
			state.mu.Unlock()
			return
		}
		prev.cancel()
		delete(state.pages, device)
	}
	if !lookup || s.ctx.Err() != nil {
		state.mu.Unlock()
		return
	}
	for key, page := range state.pages {
		if !page.expires.IsZero() && !now.Before(page.expires) {
			delete(state.pages, key)
		}
	}
	if len(state.pages) >= maxTitlePageDevices {
		state.mu.Unlock()
		return
	}
	if state.pages == nil {
		state.pages = make(map[titlePageDevice]*titlePageLookup)
	}
	ctx, cancel := context.WithCancel(s.ctx)
	page := &titlePageLookup{title: t.Key, searchAll: searchAll, cancel: cancel}
	state.pages[device] = page
	wait := state.wait
	state.mu.Unlock()
	if wait == nil {
		wait = waitForTitlePage
	}
	viewer := *pr.User
	title := *t
	caps := s.clientCapsForKey(pr, t.Key)
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer cancel()
		if !wait(ctx, titlePageDelay) || ctx.Err() != nil {
			return
		}
		state.mu.Lock()
		if state.pages[device] != page || ctx.Err() != nil {
			state.mu.Unlock()
			return
		}
		now := s.now()
		if searchAll {
			if now.Before(state.nextSearch[device.viewer]) {
				// Another device or page already used this viewer's turn.
				page.expires = state.nextSearch[device.viewer]
				state.mu.Unlock()
				return
			}
			for viewer, next := range state.nextSearch {
				if !now.Before(next) {
					delete(state.nextSearch, viewer)
				}
			}
			if state.nextSearch == nil {
				state.nextSearch = make(map[int64]time.Time)
			}
			state.nextSearch[device.viewer] = now.Add(titlePageSearchGap)
		}
		state.mu.Unlock()
		lookupCtx, stop := context.WithTimeout(ctx, 45*time.Second)
		info, found := source.LookupTitlePage(lookupCtx, frontend.ResolveRequest{Title: &title, User: &viewer, Client: caps}, searchAll)
		finished := lookupCtx.Err() == nil
		stop()
		state.mu.Lock()
		if state.pages[device] != page || ctx.Err() != nil {
			state.mu.Unlock()
			return
		}
		page.expires = s.now().Add(titlePageMissTTL)
		if found && finished {
			page.info = info
			page.expires = s.now().Add(titlePageFactsTTL)
		}
		state.mu.Unlock()
		if found && finished && ctx.Err() == nil {
			s.notifyDetailMedia(title.Key, title.Type, title.Title, viewer.ID)
		}
	}()
}

// Apply only the facts shown on the page. The issued Media, Part and stream
// identities still refer to the regular Auto choice.
func (s *Server) projectTitlePageFacts(pr *Request, t *frontend.Title, md *model.Metadata) {
	if len(md.Media) == 0 || pr.detailTracksKnown || pr.playbackMetadata || pr.playIntentVersionKey == t.Key {
		return
	}
	s.titlePages.mu.Lock()
	page := s.titlePages.pages[titlePageDeviceFor(pr)]
	var info frontend.MediaInfo
	if page != nil && page.title == t.Key && page.searchAll == s.cfg().Resolver.SearchAllOnTitleOpen && s.now().Before(page.expires) {
		info = page.info
	}
	s.titlePages.mu.Unlock()
	if len(info.Streams) == 0 {
		return
	}
	facts := buildFileMedia(t, info, 1, "")
	media := &md.Media[0]
	if facts.Height > 0 {
		media.Width, media.Height, media.VideoResolution, media.AspectRatio = facts.Width, facts.Height, facts.VideoResolution, facts.AspectRatio
	}
	if facts.VideoCodec != "" {
		media.VideoCodec = facts.VideoCodec
	}
	if facts.AudioCodec != "" {
		media.AudioCodec, media.AudioChannels, media.AudioProfile = facts.AudioCodec, facts.AudioChannels, facts.AudioProfile
	}
	if len(media.Part) == 0 {
		return
	}
	audio := pickAudio(info, s.audioLanguages(pr.User))
	video := info.Video()
	for i := range media.Part[0].Stream {
		stream := &media.Part[0].Stream[i]
		switch stream.StreamType {
		case 1:
			if video != nil && video.Height > 0 {
				stream.Width, stream.Height, stream.BitDepth = video.Width, video.Height, video.BitDepth
				stream.ColorSpace, stream.ColorPrimaries, stream.ColorTrc = video.ColorSpace, video.ColorPrimaries, video.ColorTransfer
				stream.DOVIPresent, stream.DOVIProfile = boolPtrIf(video.DolbyVision), video.DolbyVisionProfile
				if video.DolbyVisionCompatibilityID > 0 {
					stream.DOVIBLCompatID = model.Ptr(video.DolbyVisionCompatibilityID)
				} else {
					stream.DOVIBLCompatID = nil
				}
				stream.DisplayTitle = videoDisplayTitle(*video)
				stream.ExtendedDisplayTitle = extendedTitle(*video, stream.DisplayTitle, plexCodec(video.Codec))
			}
		case 2:
			if audio >= 0 && audio < len(info.Streams) && info.Streams[audio].Codec != "" {
				track := info.Streams[audio]
				stream.Codec, stream.Channels = plexCodec(track.Codec), track.Channels
				stream.DisplayTitle = audioDisplayTitle(track)
				stream.ExtendedDisplayTitle = extendedTitle(track, stream.DisplayTitle, stream.Codec)
			}
		}
	}
}

package sessions

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"path"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/disc"
	"github.com/braedonsaunders/ether/internal/frontend"
	"github.com/braedonsaunders/ether/internal/iso"
)

const (
	// Disc menu backgrounds are looping/decorative plates behind interactive
	// overlays and never need 4K HDR or high-bitrate UHD remuxes that can
	// overwhelm constrained TV decoders (e.g. hardware VBS buffer limits).
	discMenuMaxWidth       = 1920
	discMenuMaxHeight      = 1080
	discMenuMaxBitrateKbps = 20000

	discMenuStillCacheMaxEntries = 64
	discMenuStillCacheMaxBytes   = 16 << 20
)

type discOpenKey struct{}
type discSelectionKey struct{}
type discAudioOnlyKey struct{}
type discInfoObserverKey struct{}

type discOpenAttempt struct {
	capture  func(*core.PlaySession) error
	excluded []string
	release  string
	expected string
}

var errDiscSourceCaptured = errors.New("disc source captured")

type discStillExtractor interface {
	ExtractStill(ctx context.Context, inputURL string, info core.MediaInfo, start time.Duration, maxWidth, maxHeight int) (contentType string, data []byte, err error)
}

type discTargetKey struct {
	playlist int
	dvdVTS   int
	dvdMenu  bool
	dvdFirst uint32
	dvdLast  uint32
}

func makeDiscTargetKey(target disc.PlaybackTarget) discTargetKey {
	k := discTargetKey{playlist: -1}
	if target.Playlist != nil {
		k.playlist = *target.Playlist
	}
	if target.DVD != nil {
		k.dvdVTS = target.DVD.VTS
		k.dvdMenu = target.DVD.Menu
		k.dvdFirst = target.DVD.FirstSector
		k.dvdLast = target.DVD.LastSector
	}
	return k
}

type discMenuStillKey struct {
	releaseID string
	target    discTargetKey
	startDeci int64
	maxWidth  int
	maxHeight int
}

type discMenuStill struct {
	contentType string
	data        []byte
	at          time.Time
}

type discMenuStillCall struct {
	done        chan struct{}
	contentType string
	data        []byte
	err         error
}

// OpenDisc uses the ordinary catalogue playback authorization and release
// selection, then retains the selected disc without opening a player.
func (b *Broker) OpenDisc(ctx, lifetime context.Context, req frontend.PlanRequest, start string) (frontend.DiscSource, error) {
	if req.Protocol != "vela" || req.Item == 0 || req.Item.IsPluginKey() {
		return frontend.DiscSource{}, disc.ErrUnsupported
	}
	var media core.DiscMedia
	var format disc.DiscFormat
	var discReleaseID string
	var attempt *discOpenAttempt
	var operationCtx context.Context
	capture := func(ps *core.PlaySession) error {
		src, ok := ps.Source.(core.DiscMediaSource)
		if !ok {
			return disc.ErrUnsupported
		}
		var err error
		media, err = src.OpenDisc(operationCtx, lifetime)
		if err != nil {
			return err
		}
		if m, ok := ps.Source.(interface{ DiscMenus() iso.Menus }); ok {
			format = m.DiscMenus().Engine(start)
		}
		if format == disc.BDJ && b.videoOff(req.Caps) {
			_ = media.Close()
			return frontend.ErrVideoTranscodingDisabled
		}
		if format == "" {
			_ = media.Close()
			return disc.ErrUnsupported
		}
		if attempt != nil && attempt.expected != "" && !discFormatMatchesOffer(format, attempt.expected) {
			_ = media.Close()
			return fmt.Errorf("disc format %s does not match selected %s offer: %w", format, attempt.expected, disc.ErrUnsupported)
		}
		discReleaseID = ps.SourceReleaseID()
		b.rememberDiscTitle(req.Viewer.ID, req.Item, ps.Source, discReleaseID)

		return errDiscSourceCaptured
	}
	attempt = &discOpenAttempt{capture: capture}
	openCtx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	operationCtx = openCtx
	explicitDisc := req.Version != "" || req.ResolvedRelease != ""
	var lastErr error
	attempted := 0
	for tries := 0; tries < 3; tries++ {
		media, format, discReleaseID = nil, "", ""
		attempt.release, attempt.expected = "", ""
		_, err := b.plan(context.WithValue(core.WithExplicitPlay(core.WithDiscNavigation(openCtx)), discOpenKey{}, attempt), req, false)
		attempted = tries + 1
		if errors.Is(err, errDiscSourceCaptured) {
			lastErr = nil
			break
		}
		lastErr = err
		if explicitDisc || attempt.release == "" || openCtx.Err() != nil {
			break
		}
		attempt.excluded = append(attempt.excluded, attempt.release)
		// An opaque version handle is authoritative for the first attempt only.
		// Once that concrete disc fails, continue with the next ranked authored
		// disc instead of resolving the same handle again or falling back to video.
		req.Version, req.ResolvedRelease = "", ""
		req.Intent.ExactVersion = false
	}
	if lastErr != nil {
		if openCtx.Err() != nil && !errors.Is(lastErr, context.Canceled) && !errors.Is(lastErr, context.DeadlineExceeded) {
			lastErr = errors.Join(lastErr, openCtx.Err())
		}
		return frontend.DiscSource{}, fmt.Errorf("no disc candidate opened after %d attempt(s): %w", attempted, lastErr)
	}
	var probedMu sync.Mutex
	probedInfo := make(map[discTargetKey]core.MediaInfo)
	rememberProbed := func(target disc.PlaybackTarget, info core.MediaInfo) {
		if info.Video() == nil {
			return
		}
		probedMu.Lock()
		if len(probedInfo) >= 32 {
			clear(probedInfo)
		}
		probedInfo[makeDiscTargetKey(target)] = info
		probedMu.Unlock()
	}
	lookupProbed := func(target disc.PlaybackTarget) (core.MediaInfo, bool) {
		probedMu.Lock()
		info, ok := probedInfo[makeDiscTargetKey(target)]
		probedMu.Unlock()
		return info, ok
	}

	return frontend.DiscSource{
		Binding: disc.Binding{
			Format: format,
			Source: media,
			MenuStill: func(ctx context.Context, target disc.PlaybackTarget) (string, []byte, error) {
				maxW, maxH := discMenuStillBounds(req)
				startSec := target.StartSeconds
				if math.IsNaN(startSec) || math.IsInf(startSec, 0) || startSec < 0 {
					startSec = 0
				}
				key := discMenuStillKey{
					releaseID: discReleaseID,
					target:    makeDiscTargetKey(target),
					startDeci: int64(math.Round(startSec * 10)),
					maxWidth:  maxW,
					maxHeight: maxH,
				}
				return b.getOrExtractDiscMenuStill(ctx, key, func(ctx context.Context) (string, []byte, error) {
					return b.extractDiscMenuStill(ctx, media, target, lookupProbed, time.Duration(startSec*float64(time.Second)), maxW, maxH)
				})
			},
			Close: func() { _ = media.Close() },
		},
		Plan: func(ctx context.Context, target disc.PlaybackTarget, position frontend.PlayIntent) (frontend.PlayPlan, error) {
			selected := req
			selected.Version, selected.ResolvedRelease = "", ""
			selected.Intent = position
			menu := target.Menu || (target.DVD != nil && target.DVD.Menu)
			planCtx := core.WithDiscNavigation(ctx)
			if menu {
				selected.Intent.DeclaredCaps = false
				b.stampViewerTranscoding(selected.Viewer, &selected.Caps)
				if target.AudioOnly {
					selected.Intent.OriginalPlayback = nil
					selected.Intent.Options.DirectPlay = false
					selected.Intent.Options.Protocol = core.ProtocolHTTP
					planCtx = context.WithValue(planCtx, discAudioOnlyKey{}, true)
				} else {
					if !b.videoOff(selected.Caps) {
						constrainDiscMenuPlan(&selected)
					}
					planCtx = context.WithValue(planCtx, discInfoObserverKey{}, func(info core.MediaInfo) {
						rememberProbed(target, info)
					})
				}
			}
			identity := "disc:" + rand.Text()
			selection := core.KindInput{
				SourceID: identity, Exact: true, DeferSupersession: true,
				OpenCandidate: func(ctx context.Context, excluded []string) (core.MediaSource, core.Release, error) {
					if len(excluded) != 0 {
						return nil, core.Release{}, core.ErrNotAvailable
					}
					src, err := media.Select(ctx, target)
					if err != nil {
						return nil, core.Release{}, err
					}
					return src, core.Release{ID: identity, Size: src.Size(), Name: src.Name(), Protocol: core.ProtocolHTTP}, nil
				},
			}
			// A fresh identity keeps every authored cell/playlist out of the
			// ordinary title's prepared-source and resume slots.
			selection.PreferSourceID = identity
			return b.Plan(context.WithValue(planCtx, discSelectionKey{}, selection), selected)
		},
	}, nil
}

func discFormatMatchesOffer(actual disc.DiscFormat, offered string) bool {
	switch offered {
	case "dvd":
		return actual == disc.DVD
	case "bluray":
		return actual == disc.HDMV || actual == disc.BDJ
	default:
		return false
	}
}

func audioOnlyMediaInfo(info core.MediaInfo) core.MediaInfo {
	cloned := core.CloneMediaInfo(info)
	streams := make([]core.StreamInfo, 0, len(cloned.Streams))
	for _, s := range cloned.Streams {
		if s.Type == "audio" {
			streams = append(streams, s)
		}
	}
	cloned.Streams = streams
	return cloned
}

func discMenuStillBounds(req frontend.PlanRequest) (int, int) {
	maxH := stricterLimit(stricterLimit(req.Intent.Options.MaxHeight, req.Caps.MaxHeight), stricterLimit(discMenuMaxHeight, req.Intent.Options.ToneMapMaxHeight))
	if maxH <= 0 {
		maxH = discMenuMaxHeight
	}
	maxW := stricterLimit(req.Intent.Options.MaxWidth, discMenuMaxWidth)
	if maxW <= 0 {
		maxW = discMenuMaxWidth
	}
	if maxH < discMenuMaxHeight && maxW == discMenuMaxWidth {
		maxW = maxH * 16 / 9
	}
	return maxW, maxH
}

func (b *Broker) getOrExtractDiscMenuStill(ctx context.Context, key discMenuStillKey, extract func(context.Context) (string, []byte, error)) (string, []byte, error) {
	cacheable := key.releaseID != ""
	for range 2 {
		if cacheable {
			b.mu.Lock()
			if entry, ok := b.discMenuStills[key]; ok {
				entry.at = b.deps.Now()
				b.discMenuStills[key] = entry
				data := slices.Clone(entry.data)
				ct := entry.contentType
				b.mu.Unlock()
				return ct, data, nil
			}
			if flight := b.discMenuStillFlight[key]; flight != nil {
				b.mu.Unlock()
				select {
				case <-flight.done:
					if flight.err != nil {
						if errors.Is(flight.err, context.Canceled) && ctx.Err() == nil {
							continue
						}
						return "", nil, flight.err
					}
					return flight.contentType, slices.Clone(flight.data), nil
				case <-ctx.Done():
					return "", nil, ctx.Err()
				}
			}
			flight := &discMenuStillCall{done: make(chan struct{})}
			if b.discMenuStillFlight == nil {
				b.discMenuStillFlight = make(map[discMenuStillKey]*discMenuStillCall)
			}
			b.discMenuStillFlight[key] = flight
			b.mu.Unlock()

			ct, data, err := extract(ctx)
			b.mu.Lock()
			delete(b.discMenuStillFlight, key)
			if err == nil && len(data) > 0 && len(data) <= discMenuStillCacheMaxBytes {
				b.putDiscMenuStillLocked(key, ct, data)
			}
			flight.contentType, flight.data, flight.err = ct, slices.Clone(data), err
			close(flight.done)
			b.mu.Unlock()
			if err != nil {
				return "", nil, err
			}
			return ct, data, nil
		}
		return extract(ctx)
	}
	return "", nil, context.Canceled
}

func (b *Broker) putDiscMenuStillLocked(key discMenuStillKey, contentType string, data []byte) {
	if b.discMenuStills == nil {
		b.discMenuStills = make(map[discMenuStillKey]discMenuStill)
	}
	if prev, ok := b.discMenuStills[key]; ok {
		b.discMenuStillBytes -= len(prev.data)
		delete(b.discMenuStills, key)
	}
	for len(b.discMenuStills) >= discMenuStillCacheMaxEntries || b.discMenuStillBytes+len(data) > discMenuStillCacheMaxBytes {
		if len(b.discMenuStills) == 0 {
			break
		}
		var oldestKey discMenuStillKey
		var oldestAt time.Time
		first := true
		for k, entry := range b.discMenuStills {
			if first || entry.at.Before(oldestAt) {
				oldestKey, oldestAt, first = k, entry.at, false
			}
		}
		b.discMenuStillBytes -= len(b.discMenuStills[oldestKey].data)
		delete(b.discMenuStills, oldestKey)
	}
	b.discMenuStills[key] = discMenuStill{contentType: contentType, data: slices.Clone(data), at: b.deps.Now()}
	b.discMenuStillBytes += len(data)
}

func (b *Broker) extractDiscMenuStill(ctx context.Context, media core.DiscMedia, target disc.PlaybackTarget, lookupProbed func(disc.PlaybackTarget) (core.MediaInfo, bool), start time.Duration, maxW, maxH int) (string, []byte, error) {
	extractor, ok := b.deps.Transcoder.(discStillExtractor)
	if !ok {
		return "", nil, disc.ErrUnsupported
	}
	src, err := media.Select(ctx, target)
	if err != nil {
		return "", nil, err
	}
	defer func() { _ = src.Close() }()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", nil, err
	}
	token := "/" + rand.Text() + "/"
	name := path.Base(src.Name())
	if name == "" || name == "." || name == "/" {
		name = "menu.m2ts"
	}
	wantPath := token + name
	srv := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != wantPath {
				http.NotFound(w, r)
				return
			}
			http.ServeContent(w, r, name, time.Time{}, io.NewSectionReader(src, 0, src.Size()))
		}),
	}
	go func() { _ = srv.Serve(ln) }()
	defer func() { _ = srv.Close() }()

	inputURL := "http://" + ln.Addr().String() + wantPath
	info, hasInfo := lookupProbed(target)
	if !hasInfo || info.Video() == nil {
		probed, err := b.deps.Transcoder.Probe(ctx, inputURL)
		if err != nil {
			return "", nil, err
		}
		info = *probed
	}
	return extractor.ExtractStill(ctx, inputURL, info, start, maxW, maxH)
}

// constrainDiscMenuPlan caps interactive disc menu background delivery to a
// universally decodable format (<=1080p SDR, H.264 when supported, bounded
// bitrate) while leaving native <=1080p H.264 SDR menus free to remux.
func constrainDiscMenuPlan(req *frontend.PlanRequest) {
	req.Intent.DeclaredCaps = false
	req.Intent.OriginalPlayback = nil
	if req.Intent.Options.DirectStream {
		req.Intent.Options.DirectPlay = false
	}

	menuHeight := stricterLimit(discMenuMaxHeight, req.Intent.Options.ToneMapMaxHeight)
	req.Intent.Options.MaxWidth = stricterLimit(req.Intent.Options.MaxWidth, discMenuMaxWidth)
	req.Intent.Options.MaxHeight = stricterLimit(req.Intent.Options.MaxHeight, menuHeight)
	req.Intent.Options.ToneMapMaxHeight = stricterLimit(req.Intent.Options.ToneMapMaxHeight, menuHeight)
	req.Intent.Options.MaxBitrateKbps = stricterLimit(req.Intent.Options.MaxBitrateKbps, discMenuMaxBitrateKbps)

	req.Caps.MaxHeight = stricterLimit(req.Caps.MaxHeight, menuHeight)
	req.Caps.MaxBitrateKbps = stricterLimit(req.Caps.MaxBitrateKbps, discMenuMaxBitrateKbps)

	req.Caps.HDR10 = false
	req.Caps.HDRFormats = nil
	req.Caps.ExplicitNoHDR = true
	req.Caps.DolbyVision = false
	req.Caps.DolbyVisionBaseOnly = true
	req.Caps.DVProfiles = nil
	req.Caps.DVProfileVariants = nil
	req.Caps.DVProfilesExplicit = true
	req.Caps.DVProfilesForced = false

	if len(req.Caps.VideoCodecs) == 0 || req.Caps.SupportsVideo("h264") {
		req.Caps.VideoCodecs = []string{"h264"}
		req.Caps.TranscodeVideoCodecs = []string{"h264"}
		req.Caps.Profiles = constrainDiscMenuProfiles(req.Caps.Profiles, "h264")
	}
}

func constrainDiscMenuProfiles(p *core.ClientCapabilityProfiles, videoCodec string) *core.ClientCapabilityProfiles {
	if p == nil {
		return nil
	}
	cp := *p
	if len(p.DirectPlay) > 0 {
		filtered := make([]core.ClientDirectPlayProfile, 0, len(p.DirectPlay))
		matchedVideo := false
		for _, dp := range p.DirectPlay {
			if dp.MediaType != "" && !strings.EqualFold(dp.MediaType, "video") {
				filtered = append(filtered, dp)
				continue
			}
			if len(dp.VideoCodecs) == 0 || profileContains(dp.VideoCodecs, videoCodec) {
				dp.VideoCodecs = []string{videoCodec}
				filtered = append(filtered, dp)
				matchedVideo = true
			}
		}
		if matchedVideo {
			cp.DirectPlay = filtered
		}
	}
	if len(p.Transcoding) > 0 {
		filtered := make([]core.ClientTranscodeProfile, 0, len(p.Transcoding))
		matchedVideo := false
		for _, tp := range p.Transcoding {
			if tp.MediaType != "" && !strings.EqualFold(tp.MediaType, "video") {
				filtered = append(filtered, tp)
				continue
			}
			if len(tp.VideoCodecs) == 0 || profileContains(tp.VideoCodecs, videoCodec) {
				tp.VideoCodecs = []string{videoCodec}
				filtered = append(filtered, tp)
				matchedVideo = true
			}
		}
		if matchedVideo {
			cp.Transcoding = filtered
		}
	}
	return &cp
}

type discTitleKey struct {
	viewer int64
	item   core.RatingKey
}

type discTitle struct {
	menus   iso.Menus
	release string
	until   time.Time
}

func (b *Broker) rememberDiscTitle(viewer int64, item core.RatingKey, source core.MediaSource, release string) {
	key := discTitleKey{viewer, item}
	var menus iso.Menus
	if src, ok := source.(interface{ DiscMenus() iso.Menus }); ok {
		menus = src.DiscMenus()
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if menus.Format == "" {
		return
	}
	if b.discTitles == nil || len(b.discTitles) >= 4096 {
		b.discTitles = make(map[discTitleKey]discTitle)
	}
	b.discTitles[key] = discTitle{menus: menus, release: release, until: b.deps.Now().Add(24 * time.Hour)}
}

// CachedDisc is a projection of resolved playback facts and performs no I/O.
func (b *Broker) CachedDisc(viewer int64, item frontend.RatingKey) (string, disc.DiscFormat) {
	b.mu.Lock()
	entry := b.discTitles[discTitleKey{viewer, item}]
	b.mu.Unlock()
	if !entry.until.After(b.deps.Now()) {
		return "", ""
	}
	if entry.menus.TopMenu != "" {
		return entry.menus.Format, entry.menus.TopMenu
	}
	return entry.menus.Format, entry.menus.FirstPlay
}

func (b *Broker) CachedDiscRelease(viewer int64, item frontend.RatingKey, release string) (string, disc.DiscFormat) {
	b.mu.Lock()
	entry := b.discTitles[discTitleKey{viewer, item}]
	b.mu.Unlock()
	if entry.release != release || !entry.until.After(b.deps.Now()) {
		return "", ""
	}
	return entry.menus.Format, entry.menus.Engine("topMenu")
}

func (b *Broker) AuthorizeDisc(ctx context.Context, req frontend.PlanRequest) error {
	v, err := b.viewer(ctx, req.Viewer)
	if err != nil {
		return err
	}
	v, err = b.confirmCurrent(ctx, v, req.Caps)
	if err != nil {
		return err
	}
	lookup := b.deps.CurrentMediaLookup
	if lookup == nil {
		lookup = b.deps.MediaLookup
	}
	if lookup == nil {
		lookup = b.deps.Lookup
	}
	title, err := lookup(core.WithLiveApp(ctx, string(req.Protocol)), v, req.Device, req.Item)
	if err != nil {
		return err
	}
	if title == nil || title.Key != req.Item || title.IsFutureRelease(b.deps.Now()) {
		return frontend.ErrNotFound
	}
	return nil
}

func firstDiscOffer(variants []core.ReleaseVariant, release string) *core.ReleaseVariant {
	return firstDiscOfferExcluding(variants, release, nil)
}

func firstDiscOfferExcluding(variants []core.ReleaseVariant, release string, excluded []string) *core.ReleaseVariant {
	for i := range variants {
		if v := &variants[i]; v.DiscFormat != "" && (release == "" || v.Release.ID == release) && !slices.Contains(excluded, v.Release.ID) {
			return v
		}
	}
	return nil
}

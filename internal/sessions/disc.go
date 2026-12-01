package sessions

import (
	"context"
	"crypto/rand"
	"errors"
	"strings"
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
)

type discOpenKey struct{}
type discSelectionKey struct{}

var errDiscSourceCaptured = errors.New("disc source captured")

// OpenDisc uses the ordinary catalogue playback authorization and release
// selection, then retains the selected disc without opening a player.
func (b *Broker) OpenDisc(ctx, lifetime context.Context, req frontend.PlanRequest, start string) (frontend.DiscSource, error) {
	if req.Protocol != "vela" || req.Item == 0 || req.Item.IsPluginKey() {
		return frontend.DiscSource{}, disc.ErrUnsupported
	}
	var media core.DiscMedia
	var format disc.DiscFormat
	capture := func(ps *core.PlaySession) error {
		src, ok := ps.Source.(core.DiscMediaSource)
		if !ok {
			return disc.ErrUnsupported
		}
		var err error
		media, err = src.OpenDisc(ctx, lifetime)
		if err != nil {
			return err
		}
		if m, ok := ps.Source.(interface{ DiscMenus() iso.Menus }); ok {
			format = m.DiscMenus().Engine(start)
		}
		b.rememberDiscTitle(req.Viewer.ID, req.Item, ps.Source, ps.SourceReleaseID())
		if format == disc.BDJ && b.videoOff(req.Caps) {
			_ = media.Close()
			return frontend.ErrVideoTranscodingDisabled
		}
		if format == "" {
			_ = media.Close()
			return disc.ErrUnsupported
		}

		return errDiscSourceCaptured
	}
	_, err := b.plan(context.WithValue(core.WithExplicitPlay(core.WithDiscNavigation(ctx)), discOpenKey{}, capture), req, false)
	if !errors.Is(err, errDiscSourceCaptured) {
		return frontend.DiscSource{}, err
	}
	return frontend.DiscSource{
		Binding: disc.Binding{Format: format, Source: media, Close: func() { _ = media.Close() }},
		Plan: func(ctx context.Context, target disc.PlaybackTarget, position frontend.PlayIntent) (frontend.PlayPlan, error) {
			selected := req
			selected.Version, selected.ResolvedRelease = "", ""
			selected.Intent = position
			if target.Menu || (target.DVD != nil && target.DVD.Menu) {
				selected.Intent.DeclaredCaps = false
				b.stampViewerTranscoding(selected.Viewer, &selected.Caps)
				if !b.videoOff(selected.Caps) {
					constrainDiscMenuPlan(&selected)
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
			return b.Plan(context.WithValue(core.WithDiscNavigation(ctx), discSelectionKey{}, selection), selected)
		},
	}, nil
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
	for i := range variants {
		if v := &variants[i]; v.DiscFormat != "" && (release == "" || v.Release.ID == release) {
			return v
		}
	}
	return nil
}

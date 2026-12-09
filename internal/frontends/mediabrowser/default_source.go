package mediabrowser

import (
	"context"
	"net/http"

	"github.com/braedonsaunders/ether/internal/frontend"
	"github.com/braedonsaunders/ether/internal/frontend/kit/caps"
	"github.com/braedonsaunders/ether/internal/frontend/kit/ids"
)

// defaultMediaSource does not identify a release. The broker is the sole
// authority for compatibility and lazy-stream issuance; failures leave the
// offer without playback claims or a stream URL.
func (i *instance) defaultMediaSource(r *http.Request, viewer *frontend.Viewer, credential string, key frontend.RatingKey) map[string]any {
	id := ids.RatingKeyGUID(key)
	media := frontend.MediaInfo{Estimated: true}
	source := i.mediaSourceDTO(id, media)
	defer func() {
		i.mediaSourceDialect(source)
		if i.protocol == "emby" {
			i.embyMediaSourceDTO(source, id, media)
		}
		if i.protocol == "jellyfin" {
			i.jellyfinMediaSourceDTO(source, media, false)
		}
	}()
	if i.host.Sessions == nil || i.host.Capabilities == nil || listMediaEstimate(r) {
		return source
	}
	dev := device(r)
	capability, err := i.host.Capabilities.Build(i.identityContext(r), frontend.CapabilityRequest{Viewer: viewer, Device: caps.DeviceInfo{Protocol: i.protocol, ClientID: dev.ID, Product: dev.Client, DeviceName: dev.DeviceName, Version: dev.Version}, UserAgent: r.UserAgent()})
	if err != nil {
		return source
	}
	planReq := frontend.PlanRequest{Viewer: viewer, Device: dev, Protocol: i.protocol, Item: key, Caps: capability.Client, Intent: frontend.PlayIntent{Estimate: true, Options: frontend.DecideOptions{DirectPlay: true, DirectStream: true}}}
	plan, err := i.host.Sessions.Plan(i.identityContext(r), planReq)
	if err != nil {
		return source
	}
	media = plan.Media
	media.Estimated = media.Estimated || plan.Estimated
	source = i.mediaSourceDTO(id, media)
	source["SupportsDirectPlay"], source["SupportsDirectStream"], source["SupportsTranscoding"] = plan.DirectPlay, plan.DirectStream, plan.Transcoding
	if i.protocol == "jellyfin" {
		offerJellyfinStatic(source, planReq.Intent.Options)
	}
	if plan.DirectPlay || plan.DirectStream {
		if path := i.lazySourceURL(r, credential, planReq); path != "" {
			source["Path"] = path
		}
	}
	return source
}

// warmCachedDetail repeats warmDetail for a detail page served from the
// browse cache. The handler marked key only when its own conditions held (a
// movie or episode, no version handle, not a book), and the cache key covers
// the URL, credentials and device, so the same warm-up runs again.
func (i *instance) warmCachedDetail(r *http.Request, key frontend.RatingKey) {
	v, _, err := i.viewer(r)
	if err != nil || v == nil {
		return
	}
	// The warm-up's own admission outlives the response; only its synchronous
	// checks are bounded here and tied to the instance lifetime.
	base := context.WithoutCancel(r.Context())
	req := r.Clone(base)
	i.startBackground(func(life context.Context) {
		ctx, cancel := context.WithTimeout(base, cachedDetailWarmLimit)
		defer cancel()
		stop := context.AfterFunc(life, cancel)
		defer stop()
		i.warmDetail(req.WithContext(ctx), v, key)
	})
}

// warmDetail starts the broker's detail-page warm-up for a playable item.
// The broker prefers this device's most recent playback declaration.
func (i *instance) warmDetail(r *http.Request, viewer *frontend.Viewer, key frontend.RatingKey) {
	warmer, ok := i.host.Sessions.(frontend.DetailWarmer)
	if !ok || i.host.Capabilities == nil || viewer == nil {
		return
	}
	dev := device(r)
	capability, err := i.host.Capabilities.Build(i.identityContext(r), frontend.CapabilityRequest{Viewer: viewer, Device: caps.DeviceInfo{Protocol: i.protocol, ClientID: dev.ID, Product: dev.Client, DeviceName: dev.DeviceName, Version: dev.Version}, UserAgent: r.UserAgent()})
	if err != nil {
		return
	}
	warmer.WarmDetail(i.identityContext(r), frontend.PlanRequest{
		Viewer: viewer, Device: dev, Protocol: i.protocol, Item: key, Caps: capability.Client,
		Intent: frontend.PlayIntent{ReadTracks: r.Method == http.MethodGet && fieldSet(r)["mediasources"]},
	})
}

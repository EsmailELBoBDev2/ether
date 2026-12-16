package plex

import (
	"context"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/braedonsaunders/ether/internal/frontend"
	"github.com/braedonsaunders/ether/internal/frontend/kit/lru"
)

const (
	// playIntentVersionWait bounds background header probes for other versions.
	playIntentVersionWait = 1500 * time.Millisecond
	// playIntentActiveQueueWindow bounds how long a client's active PlayQueue
	// classifies a lean pre-play /library/metadata/<id> fetch as play intent
	// for the selected or upcoming queue item.
	playIntentActiveQueueWindow = 30 * time.Minute
	// playIntentSelectedJoinWindow bounds how long a full metadata fetch for
	// the currently selected queue item joins an in-flight play probe right
	// after POST /playQueues without turning later detail-page browsing into a
	// play probe.
	playIntentSelectedJoinWindow = 30 * time.Second
)

const queuePlayProbeWait = 8 * time.Second

func plexFireTV(pr *Request) bool {
	return pr != nil && (frontend.IsFireTV(pr.Product, pr.Device) || frontend.IsFireTV("", pr.Model))
}

func preferFireTVSource(caps frontend.ClientCaps) frontend.ClientCaps {
	// A Fire TV 4K Max fetched 20–25 MB remux segments at roughly
	// 49–84 Mbps and repeatedly emptied its buffer. Give Auto enough
	// headroom for bitrate peaks and gaps between segment requests.
	// Apply this only to release selection, where oversized releases
	// remain fallbacks. The delivery decision uses the original caps.
	if strings.EqualFold(caps.Product, "Plex for Amazon FireTV") && caps.MaxBitrateKbps == 0 && !caps.NoVideoTranscode {
		caps.MaxBitrateKbps = 40_000
	}
	return caps
}

// Queue item IDs survive re-centering and ownership changes.
type queueProbeKey struct {
	userID   int64
	clientID string
	itemID   int64
}

// queueProbeWaits limits repeated background version header work for a queue item.
type queueProbeWaits struct {
	mu    sync.Mutex
	items *lru.Cache[queueProbeKey, time.Time]
}

func (w *queueProbeWaits) admit(key queueProbeKey, now time.Time, wait time.Duration) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.items == nil {
		w.items = lru.New(lru.Options[queueProbeKey, time.Time]{MaxEntries: 4 * frontend.MaxPlayQueues})
	}
	if until, ok := w.items.Get(key); ok && now.Before(until) {
		return false
	}
	w.items.Add(key, now.Add(wait))
	return true
}

type activePrepareObserver interface {
	HasActivePrepare(*frontend.User, frontend.RatingKey, frontend.ClientCaps) bool
}

// playMetadataScheduler registers a shared playback warm-up before returning.
type playMetadataScheduler interface {
	SchedulePlexPlayMetadata(context.Context, *frontend.User, frontend.RatingKey, frontend.ClientCaps, string)
}

// probePlayIntent admits preparation without spending the response's time on
// source discovery, health checks, or track probes.
func (s *Server) probePlayIntent(ctx context.Context, pr *Request, t *frontend.Title, itemID int64, play *playRequest) bool {
	if pr == nil || pr.User == nil || t == nil || !isPlayable(t.Type) || s.isExpKindKey(t.Key) || s.playback() == nil || libraryToolClient(pr) {
		return false
	}
	// These devices disclose their source-selection limits on /decision.
	if isRokuClient(pr.Platform, pr.Product) {
		return true
	}
	if googleTVStreamer(pr) && (play == nil || pr.ProfileExtra == "") {
		return false
	}
	_, _, exact := s.mediaInfoWithSource(ctx, pr, t)
	caps := s.clientCapsForKey(pr, t.Key)
	var release string
	if play != nil {
		selector := s.resolveVariantSelection(ctx, pr, play)
		if isReleaseChoice(selector) || (play.mediaIndex > 0 && selector == "" && play.requestedPart == 0) {
			return true // Let the decision resolve a release handle or an ambiguous index.
		}
		if !frontend.IsAutoVersionSelector(selector) {
			offer, _ := s.issuedVersion(s.playIdentityFor(pr, t.Key), selector)
			release = frontend.ExactVersionRelease(selector, offer)
			if release == "" {
				release = selector
			}
			if offer.Release.ID == release {
				ctx = frontend.WithExactReleaseChoice(ctx, offer.Release)
			}
		}
		caps = play.sourceSelectionCaps()
	}
	if !s.cfg().Transcode.VideoTranscodingOff() {
		caps = preferFireTVSource(caps)
	}
	first := s.queueProbeWaits.admit(queueProbeKey{pr.User.ID, pr.ClientID, itemID}, time.Now(), queuePlayProbeWait)
	if first {
		s.schedulePlayVersionHeaders(pr.User, t.Key, caps, playIntentVersionWait)
	}
	return (exact && release == "") || s.schedulePlayMetadata(ctx, pr.User, t.Key, caps, release, first, queuePlayProbeWait)
}

// Older playback hosts can still warm Auto through the blocking interface.
// Invoke it from a service-owned worker with a fresh context.
func (s *Server) schedulePlayMetadata(ctx context.Context, user *frontend.User, key frontend.RatingKey, caps frontend.ClientCaps, release string, first bool, budget time.Duration) bool {
	if scheduler, ok := s.playback().(playMetadataScheduler); ok {
		scheduler.SchedulePlexPlayMetadata(ctx, user, key, caps, release)
		return true
	}
	if prober, ok := s.playback().(frontend.PlayMetadataProber); ok && release == "" {
		if first {
			user := *user
			explicit := frontend.ExplicitPlay(ctx)
			go func() {
				work, cancel := context.WithTimeout(s.ctx, budget)
				defer cancel()
				if explicit {
					work = frontend.WithExplicitPlay(work)
				}
				_ = prober.ProbePlayMetadata(work, &user, key, caps)
			}()
		}
		return true
	}
	return false
}

func googleTVStreamer(pr *Request) bool {
	if !strings.EqualFold(pr.Product, "Plex for Android (TV)") {
		return false
	}
	for _, name := range []string{pr.Model, pr.Device} {
		switch strings.ToLower(strings.TrimSpace(name)) {
		case "kirkwood", "google tv streamer", "google tv streamer (4k)":
			return true
		}
	}
	return false
}

// An active Prepare already owns the source. Metadata reads use the stored
// tracks until that flight publishes its result.
func (s *Server) hasActivePrepare(pr *Request, t *frontend.Title) bool {
	if obs, ok := s.playback().(activePrepareObserver); ok {
		return obs.HasActivePrepare(pr.User, t.Key, s.clientCapsForKey(pr, t.Key))
	}
	return false
}

// playIntentFirstPlay recognizes a pre-play fetch for an active queue item.
func (s *Server) playIntentFirstPlay(ctx, reqCtx context.Context, pr *Request, t *frontend.Title, q url.Values) bool {
	if pr == nil || pr.User == nil || t == nil || libraryToolClient(pr) || s.isExpKindKey(t.Key) {
		return false
	}
	if _, _, exact := s.mediaInfoWithSource(ctx, pr, t); exact {
		return false
	}
	if reqCtx == nil {
		reqCtx = ctx
	}
	if plezyClient(pr) || s.queues == nil {
		return s.hasActivePrepare(pr, t)
	}
	detailPage := metadataOptionOn(q.Get("includeRelated")) || metadataOptionOn(q.Get("includeExtras"))
	maxAge := playIntentActiveQueueWindow
	if detailPage {
		maxAge = playIntentSelectedJoinWindow
	}
	role, previous, itemID := s.queues.ActiveQueueRole(pr.User.ID, pr.ClientID, t.Key, maxAge)
	switch role {
	case 1:
		reqCtx = frontend.WithExplicitPlay(reqCtx)
	case 2:
		if detailPage || t.Key.Kind() != frontend.KindEpisode || previous.Kind() != frontend.KindEpisode {
			return s.hasActivePrepare(pr, t)
		}
		reqCtx = frontend.WithNextEpisodePreparation(reqCtx, previous)
	default:
		return s.hasActivePrepare(pr, t)
	}
	return s.probePlayIntent(reqCtx, pr, t, itemID, nil)
}

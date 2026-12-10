package mediabrowser

import (
	"context"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/braedonsaunders/ether/internal/frontend"
	"github.com/braedonsaunders/ether/internal/frontend/kit/lru"
)

const rokuSegmentBudget = 2 * time.Second
const rokuSegmentSourceTTL = 30 * time.Second

type rokuSegmentKey struct {
	viewer int64
	device string
	item   string
}

type rokuSegmentSource struct {
	media   frontend.MediaInfo
	version string
	expires time.Time
}

type rokuSegmentSources struct {
	mu    sync.Mutex
	items *lru.Cache[rokuSegmentKey, rokuSegmentSource]
}

// Roku uses these fields both on detail screens and when loading the
// player. Only its segment request confirms that playback is starting.
func rokuSegmentDetail(r *http.Request) bool {
	if !isJellyfinRoku(device(r)) {
		return false
	}
	fields := fieldSet(r)
	return len(fields) == 2 && fields["chapters"] && fields["trickplay"]
}

func (i *instance) stageRokuSegments(r *http.Request, v *frontend.Viewer, wireID string, dto map[string]any, media frontend.MediaInfo, version string) {
	sources, _ := dto["MediaSources"].([]any)
	if len(sources) == 0 {
		return
	}
	sources[0].(map[string]any)["HasSegments"] = true
	key := rokuSegmentKey{v.ID, device(r).ID, strings.ToLower(wireID)}
	i.rokuSegments.mu.Lock()
	defer i.rokuSegments.mu.Unlock()
	if i.rokuSegments.items == nil {
		i.rokuSegments.items = lru.New(lru.Options[rokuSegmentKey, rokuSegmentSource]{MaxEntries: 128})
	}
	i.rokuSegments.items.Add(key, rokuSegmentSource{media, version, time.Now().Add(rokuSegmentSourceTTL)})
}

func (i *instance) rokuSegmentMarkers(r *http.Request, v *frontend.Viewer, key frontend.RatingKey, detail frontend.ItemDetail) []frontend.Marker {
	markers := detail.Markers
	if i.protocol != "jellyfin" || !isJellyfinRoku(device(r)) {
		return markers
	}
	warmer, ok := i.host.SkipMarkers.(frontend.RemoteMarkerWarmer)
	if !ok || !warmer.CanWarmMarkers(detail.Title) {
		return markers
	}
	scope := rokuSegmentKey{v.ID, device(r).ID, strings.ToLower(r.PathValue("itemId"))}
	i.rokuSegments.mu.Lock()
	var source rokuSegmentSource
	if i.rokuSegments.items != nil {
		source, _ = i.rokuSegments.items.Get(scope)
	}
	i.rokuSegments.mu.Unlock()
	if !time.Now().Before(source.expires) {
		return markers
	}

	ctx, cancel := context.WithTimeout(r.Context(), rokuSegmentBudget)
	defer cancel()
	// Leave part of the same budget to read any sources already cached.
	waitCtx, stopWait := context.WithTimeout(ctx, rokuSegmentBudget-100*time.Millisecond)
	defer stopWait()
	if source.media.Estimated || source.media.Duration <= 0 {
		plan, ok := i.planRokuSource(r.WithContext(waitCtx), v, key, source.version)
		if !ok || plan.Media.Duration <= 0 {
			return markers
		}
		source.media = plan.Media
	}
wait:
	for _, done := range warmer.WarmMarkers(detail.Title, source.media) {
		select {
		case <-ctx.Done():
			return markers
		case <-waitCtx.Done():
			break wait
		case <-done:
		}
	}
	ranges, _ := warmer.CachedMarkers(ctx, key, source.media)
	if len(ranges) == 0 {
		return markers
	}
	kinds := make(map[string]bool)
	result := make([]frontend.Marker, 0, len(ranges)+len(markers))
	for _, segment := range ranges {
		if segment.StartMS < 0 || segment.EndMS <= segment.StartMS || segment.EndMS > source.media.Duration.Milliseconds() {
			continue
		}
		m := frontend.Marker{Type: segment.Type, Start: time.Duration(segment.StartMS) * time.Millisecond, End: time.Duration(segment.EndMS) * time.Millisecond}
		if kind := mediaSegmentKind(m); kind != "" {
			kinds[kind] = true
			result = append(result, m)
		}
	}
	for _, m := range markers {
		if !kinds[mediaSegmentKind(m)] {
			result = append(result, m)
		}
	}
	sort.SliceStable(result, func(a, b int) bool { return result[a].Start < result[b].Start })
	return result
}

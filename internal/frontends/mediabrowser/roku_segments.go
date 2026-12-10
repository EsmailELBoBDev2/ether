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
const rokuSegmentWarmTTL = 30 * time.Second

type rokuSegmentKey struct {
	viewer int64
	device string
	item   string
}

type rokuSegmentWarm struct {
	media   frontend.MediaInfo
	done    []<-chan struct{}
	expires time.Time
}

type rokuSegmentWarms struct {
	mu    sync.Mutex
	items *lru.Cache[rokuSegmentKey, rokuSegmentWarm]
}

func rokuPlaybackDetail(r *http.Request) bool {
	if !isJellyfinRoku(device(r)) {
		return false
	}
	fields := fieldSet(r)
	return len(fields) == 2 && fields["chapters"] && fields["trickplay"]
}

func (i *instance) warmRokuSegments(r *http.Request, v *frontend.Viewer, wireID string, dto map[string]any, title frontend.Title, media frontend.MediaInfo, warmer frontend.RemoteMarkerWarmer) {
	sources, _ := dto["MediaSources"].([]any)
	if len(sources) == 0 {
		return
	}
	sources[0].(map[string]any)["HasSegments"] = true
	if media.Estimated || media.Duration <= 0 {
		return
	}
	done := warmer.WarmMarkers(title, media)
	if len(done) == 0 {
		return
	}
	key := rokuSegmentKey{v.ID, device(r).ID, strings.ToLower(wireID)}
	i.rokuSegments.mu.Lock()
	defer i.rokuSegments.mu.Unlock()
	if i.rokuSegments.items == nil {
		i.rokuSegments.items = lru.New(lru.Options[rokuSegmentKey, rokuSegmentWarm]{MaxEntries: 128})
	}
	i.rokuSegments.items.Add(key, rokuSegmentWarm{media, done, time.Now().Add(rokuSegmentWarmTTL)})
}

func (i *instance) rokuSegmentMarkers(r *http.Request, v *frontend.Viewer, key frontend.RatingKey, markers []frontend.Marker) []frontend.Marker {
	if i.protocol != "jellyfin" || !isJellyfinRoku(device(r)) {
		return markers
	}
	scope := rokuSegmentKey{v.ID, device(r).ID, strings.ToLower(r.PathValue("itemId"))}
	i.rokuSegments.mu.Lock()
	var warm rokuSegmentWarm
	if i.rokuSegments.items != nil {
		warm, _ = i.rokuSegments.items.Get(scope)
	}
	i.rokuSegments.mu.Unlock()
	if !time.Now().Before(warm.expires) {
		return markers
	}

	ctx, cancel := context.WithTimeout(r.Context(), rokuSegmentBudget)
	defer cancel()
	// Leave part of the same budget to read any sources already cached.
	timer := time.NewTimer(rokuSegmentBudget - 100*time.Millisecond)
	defer timer.Stop()
wait:
	for _, done := range warm.done {
		select {
		case <-ctx.Done():
			return markers
		case <-timer.C:
			break wait
		case <-done:
		}
	}
	ranges, _ := i.host.SkipMarkers.CachedMarkers(ctx, key, warm.media)
	if len(ranges) == 0 {
		return markers
	}
	kinds := make(map[string]bool)
	result := make([]frontend.Marker, 0, len(ranges)+len(markers))
	for _, segment := range ranges {
		if segment.StartMS < 0 || segment.EndMS <= segment.StartMS || segment.EndMS > warm.media.Duration.Milliseconds() {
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

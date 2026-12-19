package prerolls

import (
	"context"
	"os"
	"slices"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/braedonsaunders/ether/internal/core"
)

// Plex apps refuse an item whose Media/Part carry no analysis ("the server
// hasn't analyzed it yet", #1691), so a pre-roll is described from the probe
// of its converted file, like any analyzed PMS item. Conversion already
// probes that file; the result is kept here. A clip converted before this
// process started is probed once, on its first play, within
// clipProbeBudget. A failed probe is not retried for clipProbeRetry.
const (
	clipProbeBudget = 3 * time.Second
	clipProbeRetry  = time.Minute
)

type clipInfoEntry struct {
	size     int64
	modTime  time.Time
	info     *core.MediaInfo
	failedAt time.Time
}

type clipInfoCache struct {
	mu     sync.Mutex
	byPath map[string]clipInfoEntry
	flight singleflight.Group
}

// remember stores a probe of path as it is on disk now.
func (c *clipInfoCache) remember(path string, info *core.MediaInfo) {
	st, err := os.Stat(path)
	if err != nil || !st.Mode().IsRegular() || info == nil || info.Video() == nil {
		return
	}
	c.put(path, clipInfoEntry{size: st.Size(), modTime: st.ModTime(), info: storedClipInfo(info)})
}

func (c *clipInfoCache) put(path string, e clipInfoEntry) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.byPath == nil {
		c.byPath = map[string]clipInfoEntry{}
	}
	c.byPath[path] = e
}

func (c *clipInfoCache) get(path string) (clipInfoEntry, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.byPath[path]
	return e, ok
}

// storedClipInfo keeps the facts a client is told about. The keyframe
// index is playback-only and can be large.
func storedClipInfo(info *core.MediaInfo) *core.MediaInfo {
	out := *info
	out.Keyframes, out.KeyframesSource, out.CopyTimeline = nil, "", nil
	out.Streams = slices.Clone(info.Streams)
	out.Chapters = nil
	return &out
}

// clipInfo returns the probe of a converted clip, or nil when it cannot be
// read within the budget. The returned value is the caller's own copy.
func (s *Service) clipInfo(ctx context.Context, path string) *core.MediaInfo {
	if s.conv == nil || path == "" {
		return nil
	}
	st, err := os.Stat(path)
	if err != nil || !st.Mode().IsRegular() {
		return nil
	}
	if e, ok := s.clipInfos.get(path); ok && e.size == st.Size() && e.modTime.Equal(st.ModTime()) {
		if e.info != nil {
			return storedClipInfo(e.info)
		}
		if s.now().Sub(e.failedAt) < clipProbeRetry {
			return nil
		}
	}
	v, _, _ := s.clipInfos.flight.Do(path, func() (any, error) {
		pctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), clipProbeBudget)
		defer cancel()
		info, err := s.conv.Probe(pctx, path)
		if err != nil || info == nil || info.Video() == nil {
			if err != nil {
				s.log.Debug("probe pre-roll clip", "path", path, "err", err)
			}
			s.clipInfos.put(path, clipInfoEntry{size: st.Size(), modTime: st.ModTime(), failedAt: s.now()})
			return (*core.MediaInfo)(nil), nil
		}
		stored := storedClipInfo(info)
		s.clipInfos.put(path, clipInfoEntry{size: st.Size(), modTime: st.ModTime(), info: stored})
		return stored, nil
	})
	if info, _ := v.(*core.MediaInfo); info != nil {
		return storedClipInfo(info)
	}
	return nil
}

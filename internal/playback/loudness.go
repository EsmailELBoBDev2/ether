package playback

import (
	"time"

	"github.com/braedonsaunders/ether/internal/core"
)

func (m *Manager) queueVideoLoudness(s *session, before, at time.Duration) {
	if m.deps.QueueVideoLoudness == nil || s.ident.userID <= 0 || s.caps.Download {
		return
	}
	s.mu.Lock()
	g, decision := s.cur, s.deliveryDecision
	s.mu.Unlock()
	if g == nil || g.src == nil || (decision == nil && s.mediaBytes.Load() == 0) {
		return
	}
	info := g.infoSnapshot()
	if info.Estimated || info.DurationEstimated || info.Video() == nil ||
		core.ReachedWatchedThreshold(before, info.Duration) || !core.ReachedWatchedThreshold(at, info.Duration) {
		return
	}

	index := -1
	for _, stream := range info.Streams {
		if stream.Type != "audio" || stream.External {
			continue
		}
		if decision != nil && stream.Index == decision.AudioStream {
			index = stream.Index
			break
		}
		if index < 0 || stream.Default {
			index = stream.Index
		}
	}
	if index < 0 {
		return
	}
	m.deps.QueueVideoLoudness(core.VideoLoudnessInput{
		Key: s.ident.key, Size: g.src.Size(), Stream: index, Duration: info.Duration,
		Open: func() (core.MediaSource, func(), bool) {
			if !g.acquire() {
				return nil, nil, false
			}
			return g.src, g.release, true
		},
	})
}

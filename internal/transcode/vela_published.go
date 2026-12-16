package transcode

import (
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
)

// PublishedRange is a half-open span in title time.
type PublishedRange struct {
	StartSeconds float64 `json:"startSeconds"`
	EndSeconds   float64 `json:"endSeconds"`
}

type publishedLanding struct {
	track, segment int
	until          time.Time
}

// VelaPublishedOutput samples the active HLS clock under the publication
// lock. With a target, it accepts only a retained landing and holds that
// segment through the client's first fetch.
func (s *Session) VelaPublishedOutput(adaptive bool, fixed string, capBps int, filter func([]core.HLSRung, int) []core.HLSRung, origin, episodeOffset, duration time.Duration, target *time.Duration, accept func()) []PublishedRange {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.proto != core.ProtocolHLS || s.liveInput || s.archiveInput || s.total <= 0 ||
		s.base != origin || s.rtxTimeline || s.copyFallback || s.budgetGeneration != 0 ||
		(s.container != ContainerFMP4 && s.container != ContainerMPEGTS) {
		return nil
	}

	tracks := []int{0}
	switch {
	case fixed != "":
		tracks[0] = s.rungTrack(fixed)
	case adaptive:
		if !s.adaptiveHLS {
			return nil
		}
		rungs, _ := s.adaptiveRungsLocked()
		if capBps > 0 {
			if len(rungs) == 0 {
				return nil
			}
			rungs = filter(s.adaptiveRungsWithinBpsLocked(capBps), capBps)
		}
		tracks = tracks[:0]
		for _, rung := range rungs {
			tracks = append(tracks, s.rungTrack(rung.ID))
		}
	}

	var ranges []PublishedRange
	var segments []int
	ready := make(map[int]bool)
	var n int
	if target != nil {
		if *target < 0 || *target > time.Duration(1<<63-1)-episodeOffset || (duration > 0 && *target >= duration) {
			return nil
		}
		n = s.segForOffsetLocked(*target + episodeOffset)
	}
	for _, track := range tracks {
		if track < 0 || track >= len(s.done) || s.failedRungs[track] ||
			(s.trackDecisionLocked(track).VideoCopy && s.info.Video() != nil && !s.adaptiveCopyAligned && (s.plan == nil || !s.plan.Keyframed())) {
			continue
		}
		// A clock reset uses versioned init URIs. Until coverage can prove
		// every applicable init, omit that rendition.
		if hasInitSegment(s.container) && (s.fmp4ResetTracks[track] || !s.retainedVelaFileLocked(filepath.Join(s.dir, s.initFileLocked(track)))) {
			continue
		}
		if target != nil {
			start, end := s.velaSegmentSpanLocked(n, episodeOffset, duration)
			if *target >= start && *target < end && s.velaSegmentReadyLocked(track, n) &&
				s.retainedVelaFileLocked(s.trackSegPath(track, n)) {
				s.velaLanding = publishedLanding{track, n, s.m.now().Add(10 * time.Second)}
				accept()
				return nil
			}
			continue
		}
		for segment := range s.done[track] {
			if !ready[segment] && s.velaSegmentReadyLocked(track, segment) {
				ready[segment] = true
				segments = append(segments, segment)
			}
		}
	}
	slices.Sort(segments)
	for _, segment := range segments {
		start, end := s.velaSegmentSpanLocked(segment, episodeOffset, duration)
		if start >= end {
			continue
		}
		if last := len(ranges) - 1; last >= 0 && ranges[last].EndSeconds == start.Seconds() {
			ranges[last].EndSeconds = end.Seconds()
		} else {
			ranges = append(ranges, PublishedRange{start.Seconds(), end.Seconds()})
		}
	}
	return ranges
}

func (s *Session) velaSegmentSpanLocked(n int, episodeOffset, duration time.Duration) (time.Duration, time.Duration) {
	start, end := s.segStart(n), min(s.segStart(n+1), s.info.Duration)
	if end <= episodeOffset {
		return 0, 0
	}
	start, end = max(0, start-episodeOffset), end-episodeOffset
	if duration > 0 {
		end = min(end, duration)
	}
	return start, end
}

func (s *Session) velaSegmentReadyLocked(track, n int) bool {
	if n < 0 || n >= s.total || !s.segmentPublishedLocked(track, n) || s.velaAliases[[2]int{track, n}] {
		return false
	}
	if n == s.total-1 {
		tail := max(n, s.tailRepairEnd[track])
		for k := n + 1; k <= n+hlsTailOverflow; k++ {
			if s.done[track][k] {
				tail = max(tail, k)
			}
		}
		for k := n + 1; k <= tail; k++ {
			if !s.done[track][k] {
				return false
			}
		}
		return s.tailSettledLocked(track, n, tail)
	}
	return true
}

func (s *Session) retainedVelaFileLocked(path string) bool {
	st, err := os.Stat(path)
	return err == nil && st.Mode().IsRegular() && st.Size() > 0
}

func (s *Session) noteVelaAliasLocked(track, n int) {
	if s.velaAliases == nil {
		s.velaAliases = make(map[[2]int]bool)
	}
	s.velaAliases[[2]int{track, n}] = true
}

package transcode

import (
	"os"
)

type segmentAvailability uint8

const (
	segmentPending segmentAvailability = iota
	segmentFinalizing
	segmentReady
	segmentRetry
)

// segmentFilesLocked resolves the cached delivery phase independently of
// encoder scheduling. All returned files belong to one continuous timeline.
func (s *Session) segmentFilesLocked(track, n int) ([]string, segmentAvailability, bool) {
	done := s.done[track]
	if !done[n] {
		return nil, segmentPending, false
	}
	last := !s.isDASH() && s.total > 0 && n == s.total-1
	if last && !s.tailSettledLocked(n) {
		return nil, segmentFinalizing, false
	}
	paths := []string{s.trackSegPath(track, n)}
	seek := false
	if s.emptyAliasSize() > 0 {
		prev, served := s.mkvDelivery[track]
		seek = !served || prev.reset || (prev.segment != n-1 && prev.segment != n) || (prev.segment == n && prev.seek)
		if !seek {
			// The placeholder advances the clock when the player has the
			// covering GOP. A resume may need a newer keyframe.
			if cover := s.coveringSegLocked(track, n); cover >= 0 && cover > prev.segment {
				seek = true
			}
		}
		if seek {
			path, ok := s.decodableMKVLocked(track, n)
			if !ok {
				delete(done, n)
				_ = os.Remove(s.trackSegPath(track, n))
				return nil, segmentRetry, false
			}
			paths[0] = path
		}
	}
	if last {
		for k := n + 1; done[k]; k++ {
			paths = append(paths, s.trackSegPath(track, k))
		}
	}
	return paths, segmentReady, seek
}

// confirmAlias records complete media writes in request order. An older
// response completing late cannot undo a newer delivery or decoder reset.
func (s *Session) confirmAlias(track, n int, seq uint64, seek bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.emptyAliasSize() == 0 || seq <= s.mkvDelivery[track].seq {
		return
	}
	if s.mkvDelivery == nil {
		s.mkvDelivery = make(map[int]mkvDelivery)
	}
	s.mkvDelivery[track] = mkvDelivery{segment: n, seek: seek, seq: seq, reset: n == InitSegment}
}

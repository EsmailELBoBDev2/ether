package transcode

import (
	"net/http"
	"os"
)

// The HLS playlist folds up to two extra muxer fragments into its last URL.
const hlsTailOverflow = 2

type segmentComponent struct {
	index int
	path  string
}

type segmentAvailability uint8

const (
	segmentPending segmentAvailability = iota
	segmentFinalizing
	segmentReady
	segmentRetry
)

// segmentFilesLocked resolves the cached delivery phase independently of
// encoder scheduling. All returned files belong to one continuous timeline.
func (s *Session) segmentFilesLocked(track, n int, method string) ([]segmentComponent, segmentAvailability, int) {
	done := s.done[track]
	if !done[n] {
		return nil, segmentPending, n
	}
	last := !s.isDASH() && s.total > 0 && n == s.total-1
	tailEnd := n
	if last {
		for k := n + 1; k <= n+hlsTailOverflow; k++ {
			if done[k] {
				tailEnd = k
			}
		}
		tailEnd = max(tailEnd, s.tailRepairEnd[track])
		for k := n + 1; k <= tailEnd; k++ {
			if !done[k] {
				return nil, segmentPending, k
			}
		}
		if !s.tailSettledLocked(track, n, tailEnd) {
			return nil, segmentFinalizing, n
		}
	}
	files := []segmentComponent{{index: n, path: s.trackSegPath(track, n)}}
	if s.emptyAliasSize() > 0 {
		prev, served := s.mkvDelivery[track]
		seek := !served || (prev.segment != n-1 && prev.segment != n) || (prev.segment == n && prev.seek)
		if !seek {
			// Sequential prefetch while n-1 is still on the wire must
			// keep the empty placeholder so a continuous player's clock
			// advances. Force a GOP only when that covering keyframe has
			// not been served yet (resume after the 0/1 probe).
			if cover := s.coveringSegLocked(track, n); cover >= 0 && cover > prev.segment {
				seek = true
			}
		}
		if seek {
			cover := s.coveringSegLocked(track, n)
			if cover < 0 {
				delete(done, n)
				_ = os.Remove(s.trackSegPath(track, n))
				return nil, segmentRetry, n
			}
			files[0] = segmentComponent{index: cover, path: s.trackSegPath(track, cover)}
		}
		if method != http.MethodHead {
			if s.mkvDelivery == nil {
				s.mkvDelivery = make(map[int]mkvDelivery)
			}
			s.mkvDelivery[track] = mkvDelivery{segment: n, seek: seek}
		}
	}
	for k := n + 1; k <= tailEnd; k++ {
		files = append(files, segmentComponent{index: k, path: s.trackSegPath(track, k)})
	}
	return files, segmentReady, n
}

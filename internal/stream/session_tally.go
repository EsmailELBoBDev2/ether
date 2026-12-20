package stream

import (
	"sync"
	"sync/atomic"
)

// sessionTally counts, for one playback session reading a source, the media
// bytes the source served it and the article bytes fetched from providers
// for it: by its own reads, and by the read-ahead and play-ahead its reads
// drove. Bytes served beyond what was fetched for the session came from a
// cache: the disk cache, or articles another viewer's reads fetched.
type sessionTally struct {
	served, fetched atomic.Int64
}

func (t *sessionTally) addServed(n int) {
	if t != nil && n > 0 {
		t.served.Add(int64(n))
	}
}

func (t *sessionTally) addFetched(n int) {
	if t != nil && n > 0 {
		t.fetched.Add(int64(n))
	}
}

// sessionTallies holds one tally per playback session that read a source.
// Sessions open and close a shared source a bounded number of times, so
// entries live as long as the source.
type sessionTallies struct {
	mu sync.Mutex
	by map[string]*sessionTally
}

// of returns the tally of playID, nil for reads outside a playback session.
func (t *sessionTallies) of(playID string) *sessionTally {
	if playID == "" {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.by == nil {
		t.by = map[string]*sessionTally{}
	}
	tally := t.by[playID]
	if tally == nil {
		tally = &sessionTally{}
		t.by[playID] = tally
	}
	return tally
}

func (t *sessionTallies) bytes(playID string) (served, fetched int64) {
	t.mu.Lock()
	tally := t.by[playID]
	t.mu.Unlock()
	if tally == nil {
		return 0, 0
	}
	return tally.served.Load(), tally.fetched.Load()
}

// SessionSourceBytes implements core.SessionSourceReporter.
func (s *source) SessionSourceBytes(playID string) (served, fetched int64) {
	return s.sessions.bytes(playID)
}

// SessionSourceBytes implements core.SessionSourceReporter over every volume.
func (a *archiveVolumesSource) SessionSourceBytes(playID string) (served, fetched int64) {
	for _, v := range a.vols {
		s, f := v.SessionSourceBytes(playID)
		served += s
		fetched += f
	}
	return served, fetched
}

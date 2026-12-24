package debrid

import (
	"context"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/core"
)

// A TorBox server that answers a film with an error (5xx, without a time to
// wait) is asked for that film by one request at a time, at most once a second,
// until one is served. A film is read with several requests at once, and each
// would ask again by itself: TorBox counts all of them, and one answer tells as
// much as six. The others share it: they wait, and a failed try is one for all.
type serverErrors struct {
	mu       sync.Mutex
	failures int // in a row; 0 while the server answers
	next     time.Time
	asking   bool
	changed  chan struct{} // closed when a try has an answer
}

// serverErrorPause is the longest time between two tries. The first come sooner:
// most errors are over at once.
const serverErrorPause = time.Second

var errServerStillFails = fmt.Errorf("the server still answers with an error: %w", core.ErrSourceUnavailable)

func (s *serverErrors) changedLocked() {
	if s.changed != nil {
		close(s.changed)
		s.changed = nil
	}
}

// enter returns when the caller may ask. With try he does so for all, and calls
// answered with what came. An error says that somebody else's try has failed.
func (s *serverErrors) enter(ctx context.Context) (try bool, err error) {
	s.mu.Lock()
	seen := s.failures
	for s.failures > 0 {
		if s.failures != seen {
			s.mu.Unlock()
			return false, errServerStillFails
		}
		wait := time.Until(s.next)
		if wait <= 0 && !s.asking {
			s.asking = true
			s.mu.Unlock()
			return true, nil
		}
		if s.changed == nil {
			s.changed = make(chan struct{})
		}
		changed := s.changed
		s.mu.Unlock()
		var due <-chan time.Time
		if wait > 0 {
			due = time.After(wait)
		}
		select {
		case <-changed:
		case <-due:
		case <-ctx.Done():
			return false, ctx.Err()
		}
		s.mu.Lock()
	}
	s.mu.Unlock()
	return false, nil
}

// holds reports that a request that is no try must not be sent now.
func (s *serverErrors) holds() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.failures > 0
}

// answered notes the answer to a request: status 0 is none. Of the requests that
// were under way when the first one failed only that one counts.
func (s *serverErrors) answered(try bool, status int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if try {
		s.asking = false
	}
	switch {
	case status == http.StatusOK || status == http.StatusPartialContent:
		s.failures = 0
	case status >= 500 && (try || s.failures == 0):
		s.failures++
		s.next = time.Now().Add(min(time.Duration(s.failures*s.failures)*150*time.Millisecond, serverErrorPause))
	case !try:
		return
	}
	s.changedLocked()
}

// sharesServerErrors reports a read of a film on TorBox that somebody waits for
// or that runs ahead of him.
func (f *remoteFile) sharesServerErrors(ctx context.Context, provider string, background bool) bool {
	return !background && !isAnalysisRead(ctx) && !core.IsSubtitleRead(ctx) && f.e.mediaRoute(provider).key == config.DebridTorBox
}

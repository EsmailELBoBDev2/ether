package livetv

import (
	"sync"
	"time"
)

const (
	uhdFailuresWithin = 10 * time.Minute // a second failure this soon is more than bad luck
	uhdPause          = time.Hour
)

// uhdFailures decides when 4K channels are held back. One stopped encoder costs
// only its own channel. If a channel started after that fails too, soon after,
// every new channel starts at 1080p for a while. Channels that ran side by side
// and stopped together count as one failure.
type uhdFailures struct {
	mu    sync.Mutex
	last  time.Time
	until time.Time
}

func (f *uhdFailures) paused(now time.Time) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return now.Before(f.until)
}

// failed records that a 4K channel started at started has failed, and reports
// whether that begins a pause.
func (f *uhdFailures) failed(started, now time.Time) (until time.Time, pause bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	recent := !f.last.IsZero() && now.Sub(f.last) < uhdFailuresWithin
	if now.Before(f.until) || recent && started.Before(f.last) {
		return f.until, false
	}
	if !recent {
		f.last = now
		return f.until, false
	}
	f.last, f.until = time.Time{}, now.Add(uhdPause)
	return f.until, true
}

func (s *Service) noteUHDFailure(started time.Time) {
	now := s.o.Now()
	until, pause := s.uhdFailures.failed(started, now)
	if !pause {
		return
	}
	s.o.Logger.Warn("4K channels are held at 1080p after repeated failures", "until", until)
	if s.o.UHDPaused != nil {
		go s.o.UHDPaused(until) // never on the way to a picture
	}
}

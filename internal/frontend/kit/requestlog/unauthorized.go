package requestlog

import (
	"fmt"
	"log/slog"
	"net/netip"
	"sync"
	"time"
)

// UnauthorizedSummary reports each nonempty one-minute window of 401s.
// The first refusal opens the window, so isolated requests are reported even
// if no more traffic arrives, and idle frontends need no timer.
type UnauthorizedSummary struct {
	log *slog.Logger

	mu        sync.Mutex
	requests  int
	addresses map[netip.Addr]struct{}
}

func NewUnauthorizedSummary(log *slog.Logger) *UnauthorizedSummary {
	return &UnauthorizedSummary{log: log}
}

func (s *UnauthorizedSummary) Record(peer netip.Addr) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.requests == 0 {
		s.addresses = make(map[netip.Addr]struct{})
		time.AfterFunc(time.Minute, s.report)
	}
	s.requests++
	if peer.IsValid() {
		s.addresses[peer.Unmap().WithZone("")] = struct{}{}
	}
}

func (s *UnauthorizedSummary) report() {
	s.mu.Lock()
	requests, addresses := s.requests, len(s.addresses)
	s.requests, s.addresses = 0, nil
	s.mu.Unlock()

	s.log.Warn(fmt.Sprintf("%d unauthorized requests from %d addresses in the last minute", requests, addresses),
		"requests", requests, "addresses", addresses)
}

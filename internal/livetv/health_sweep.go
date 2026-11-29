package livetv

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"sync"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
)

type sweepResult struct {
	signature string
	available bool
}

func sweepSignature(c Channel) string {
	if c.sweepKey != "" {
		return c.sweepKey
	}
	b, _ := json.Marshal(c.StreamSources)
	return stableID(c.StreamURL, string(b))
}

func (s *Service) sweepState(c Channel) string {
	if c.Kind != "iptv" {
		return ""
	}
	if s.o.HealthSweepMinutes != nil && s.o.HealthSweepMinutes() < 0 {
		return "unchecked"
	}
	s.healthMu.RLock()
	result, ok := s.channelHealth[c.ID]
	s.healthMu.RUnlock()
	if !ok || result.signature != sweepSignature(c) {
		return "unchecked"
	}
	if result.available {
		return "available"
	}
	return "unavailable"
}

func (s *Service) wakeHealthSweep() {
	if s.sweepWake != nil {
		select {
		case s.sweepWake <- struct{}{}:
		default:
		}
	}
}

func (s *Service) hasSweepableIPTV(ctx context.Context) bool {
	if s.transcoder() == nil {
		return false
	}
	if s.o.HealthSweepMinutes != nil && s.o.HealthSweepMinutes() < 0 {
		return false
	}
	cs, err := s.allChannels(ctx)
	if err != nil {
		return false
	}
	for _, c := range cs {
		if c.Kind != "iptv" || !c.Enabled || !s.channelSourceEnabled(ctx, c.SourceID) {
			continue
		}
		if !s.hasSweepableInput(ctx, c) {
			continue
		}
		return true
	}
	return false
}

// A skipped provider keeps the sweep inconclusive. Lazy inputs don't
// participate in the sweep result at all.
func (s *Service) sweepInputPolicy(ctx context.Context, c Channel, in StreamSource) (allowed, skipped bool) {
	if !in.Enabled || isPluginStreamURL(in.URL) {
		return false, false
	}
	entry, err := s.sourceEntry(ctx, providerSourceID(c, in))
	return err == nil && entry.limit <= 0, entry.limit > 0 || errors.Is(err, core.ErrNotAvailable)
}

func (s *Service) hasSweepableInput(ctx context.Context, c Channel) bool {
	if normalizeStreamSources(&c) != nil {
		return false
	}
	for _, in := range c.StreamSources {
		if allowed, _ := s.sweepInputPolicy(ctx, c, in); allowed {
			return true
		}
	}
	return false
}

func (s *Service) healthSweepLoop() {
	defer s.wg.Done()
	for {
		if !s.hasSweepableIPTV(s.serviceContext()) {
			select {
			case <-s.serviceContext().Done():
				return
			case <-s.sweepWake:
				continue
			}
		}
		minutes := 0
		if s.o.HealthSweepMinutes != nil {
			minutes = s.o.HealthSweepMinutes()
		}
		if minutes <= 0 {
			minutes = 15
		}
		if minutes > 24*60 {
			minutes = 24 * 60
		}
		timer := s.newTimer(time.Duration(minutes) * time.Minute)
		select {
		case <-s.serviceContext().Done():
			timer.Stop()
			return
		case <-s.sweepWake:
			timer.Stop()
			continue
		case <-timer.C:
		}
		if s.o.HealthSweepMinutes != nil && s.o.HealthSweepMinutes() < 0 {
			continue
		}
		if s.transcoder() != nil {
			s.sweepChannels(s.serviceContext())
		}
	}
}

// sweepChannels performs all network work away from viewer requests. A cancelled
// sweep leaves the previous complete snapshot in place.
func (s *Service) sweepChannels(ctx context.Context) {
	cs, err := s.allChannels(ctx)
	if err != nil {
		return
	}
	jobs := make(chan Channel)
	next := make(map[string]sweepResult)
	var mu sync.Mutex
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for c := range jobs {
				signature := sweepSignature(c)
				var playable, skipped, attempted bool
				if normalizeStreamSources(&c) != nil {
					continue
				}
				for _, input := range c.StreamSources {
					allowed, deferred := s.sweepInputPolicy(ctx, c, input)
					if !allowed {
						skipped = skipped || deferred
						continue
					}
					attempted = true
					probeCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
					headers, err := s.upstreamHeaders(probeCtx, c, input)
					ss := &session{info: SessionInfo{Channel: c}}
					if err == nil {
						err = s.grantInput(ss, input, headers)
					}
					if err == nil {
						var relay string
						relay, err = s.relayInput(ss)
						if err == nil {
							var infoErr error
							info, e := s.probeLiveCached(probeCtx, sourceHealthKey(c.ID, input), relay)
							infoErr = e
							if infoErr == nil && info != nil && info.Video() != nil {
								playable = true
							}
						}
					}
					s.revokeInput(ss)
					cancel()
					if playable || ctx.Err() != nil {
						break
					}
				}
				if !attempted || (!playable && skipped) {
					continue
				}
				mu.Lock()
				next[c.ID] = sweepResult{signature: signature, available: playable}
				mu.Unlock()
			}
		}()
	}
feed:
	for _, c := range cs {
		if c.Kind != "iptv" || !c.Enabled || !s.channelSourceEnabled(ctx, c.SourceID) {
			continue
		}
		select {
		case jobs <- c:
		case <-ctx.Done():
			break feed
		}
	}
	close(jobs)
	wg.Wait()
	if ctx.Err() != nil {
		return
	}
	s.healthMu.Lock()
	changed := !maps.Equal(s.channelHealth, next)
	s.channelHealth = next
	s.healthMu.Unlock()
	if changed {
		s.bumpHealthRevision()
		s.bumpLineup()
	}
}

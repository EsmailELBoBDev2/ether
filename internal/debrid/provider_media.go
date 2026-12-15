package debrid

import (
	"context"
	"errors"
	"net"
	"net/url"
	"sync"
	"sync/atomic"
	"time"

	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/safefetch"
)

const (
	providerConnections   = 8
	providerDialGap       = 250 * time.Millisecond
	providerRefusalWindow = 15 * time.Second
	providerFirstBackoff  = 30 * time.Second
	providerMaxBackoff    = 5 * time.Minute
)

type providerMediaKey struct{}
type mediaRoute struct{ key, name string }

var ErrProviderMediaRefused = errors.New("media source temporarily unavailable")

type providerMediaError struct {
	Name  string
	Until time.Time
}

func (e *providerMediaError) Error() string { return ErrProviderMediaRefused.Error() }
func (e *providerMediaError) Unwrap() []error {
	return []error{ErrProviderMediaRefused, core.ErrSourceUnavailable}
}
func (e *providerMediaError) RetryAt() time.Time { return e.Until }

func ProviderMediaRefusal(err error) (name string, retryAt time.Time) {
	var refusal *providerMediaError
	if errors.As(err, &refusal) {
		return refusal.Name, refusal.Until
	}
	return "", time.Time{}
}

type providerDialState struct {
	open, waitingPlayback int
	next                  time.Time
	nextIdleSweep         time.Time
	failedAddr            string
	failedAt              time.Time
	retryAt               time.Time
	backoff               time.Duration
	probing               bool
}

type providerMediaBudget struct {
	mu       sync.Mutex
	states   map[string]*providerDialState
	changed  chan struct{}
	requests *hostGate
}

func newProviderMediaBudget() *providerMediaBudget {
	return &providerMediaBudget{
		states:   make(map[string]*providerDialState),
		changed:  make(chan struct{}),
		requests: newHostGate(newConnCap(providerConnections)),
	}
}

func (e *Engine) mediaRoute(provider string) mediaRoute {
	if e.svc != nil {
		if account := e.svc.entryByID(provider); account != nil {
			cfg := account.config()
			// Accounts of the same service share the server's network identity.
			key := cfg.Kind
			if cfg.Kind == config.DebridDebridge {
				// Independently hosted instances have separate delivery networks.
				if base, err := url.Parse(cfg.BaseURL); err == nil && base.Host != "" {
					key += "|" + base.Host
				}
			}
			return mediaRoute{key, displayName(cfg)}
		}
	}
	return mediaRoute{provider, provider}
}

func (e *Engine) providerRefusal(route mediaRoute) error {
	if e.providerMedia == nil || route.key == "" {
		return nil
	}
	b := e.providerMedia
	b.mu.Lock()
	defer b.mu.Unlock()
	if s := b.states[route.key]; s != nil && (e.now().Before(s.retryAt) || s.probing) {
		return s.refusal(route)
	}
	return nil
}

func (s *providerDialState) refusal(route mediaRoute) error {
	return &providerMediaError{route.name, s.retryAt}
}

func providerPlayback(ctx context.Context) bool {
	if core.IsPlaybackProbe(ctx) || core.IsReleaseHealthCheck(ctx) || core.IsWarmExtras(ctx) ||
		core.IsSubtitleRead(ctx) || isTailPrefetch(ctx) || !callerUrgent(ctx) {
		return false
	}
	if demand, _ := ctx.Value(playheadDemandKey{}).(*atomic.Bool); demand != nil && demand.Load() {
		return true
	}
	mode, ok := ctx.Value(fetchModeKey{}).(fetchMode)
	return ok && (mode == fetchUrgent || mode == fetchReadAhead || mode == fetchMetadata)
}

func (b *providerMediaBudget) signalLocked() {
	close(b.changed)
	b.changed = make(chan struct{})
}

func (e *Engine) wrapProviderDial(next dialFunc) dialFunc {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		route, _ := ctx.Value(providerMediaKey{}).(mediaRoute)
		if route.key == "" {
			return next(ctx, network, addr)
		}
		b := e.providerMedia
		b.mu.Lock()
		s := b.states[route.key]
		if s == nil {
			s = &providerDialState{}
			b.states[route.key] = s
		}
		playback := providerPlayback(ctx)
		if playback {
			s.waitingPlayback++
		}
		for {
			err := ctx.Err()
			if err == nil && (e.now().Before(s.retryAt) || s.probing) {
				err = s.refusal(route)
			}
			if err != nil {
				if playback {
					s.waitingPlayback--
					b.signalLocked()
				}
				b.mu.Unlock()
				return nil, err
			}
			gap := time.Until(s.next)
			if s.open < providerConnections && gap <= 0 && (playback || s.waitingPlayback == 0) {
				if playback {
					s.waitingPlayback--
				}
				recovery := !s.retryAt.IsZero()
				s.probing = recovery
				s.open++
				s.next = time.Now().Add(providerDialGap)
				b.mu.Unlock()

				conn, err := next(ctx, network, addr)
				e.finishProviderDial(ctx, s, route, addr, recovery, err)
				release := func() {
					b.mu.Lock()
					s.open--
					b.signalLocked()
					b.mu.Unlock()
				}
				if err != nil {
					release()
					if refusal := e.providerRefusal(route); refusal != nil {
						return nil, refusal
					}
					return nil, err
				}
				return &cappedConn{Conn: conn, release: release}, nil
			}
			if ctx.Value(speedDialKey{}) != nil {
				b.mu.Unlock()
				return nil, errSpeedDialBusy
			}
			sweepIdle := s.open >= providerConnections && time.Until(s.nextIdleSweep) <= 0
			if sweepIdle {
				s.nextIdleSweep = time.Now().Add(providerDialGap)
			}
			changed := b.changed
			b.mu.Unlock()
			if sweepIdle && e.limit != nil && e.limit.closeIdle != nil {
				e.limit.closeIdle()
			}
			// The timer also revisits a full pool when an in-use socket
			// becomes idle without closing.
			if gap <= 0 {
				gap = providerDialGap
			}
			timer := time.NewTimer(gap)
			select {
			case <-ctx.Done():
			case <-changed:
			case <-timer.C:
			}
			timer.Stop()
			b.mu.Lock()
		}
	}
}

func (e *Engine) finishProviderDial(ctx context.Context, s *providerDialState, route mediaRoute, addr string, recovery bool, err error) {
	b := e.providerMedia
	b.mu.Lock()
	defer b.mu.Unlock()
	defer b.signalLocked()
	if recovery {
		s.probing = false
	}
	if err == nil {
		if recovery || s.retryAt.IsZero() {
			s.retryAt, s.backoff, s.failedAddr = time.Time{}, 0, ""
		}
		return
	}
	if ctx.Err() != nil || safefetch.UsesProxy(ctx) {
		return
	}
	now := e.now()
	refused := isConnRefused(err) || isConnReset(err)
	if !recovery {
		if !refused || !s.retryAt.IsZero() {
			return
		}
		// One bad edge still gets normal edge rotation. A second distinct
		// endpoint refusing TCP without an intervening success trips the circuit.
		if s.failedAddr == "" || now.Sub(s.failedAt) > providerRefusalWindow || addr == s.failedAddr {
			s.failedAddr, s.failedAt = addr, now
			return
		}
	}
	s.backoff = min(providerMaxBackoff, max(providerFirstBackoff, 2*s.backoff))
	s.retryAt = now.Add(s.backoff)
	e.log.Warn("media provider is refusing connections from this server", "provider", route.name, "retryAt", s.retryAt)
}

func (e *Engine) admitProviderRequest(ctx context.Context, urgent func() bool, stop context.CancelFunc) (func(), error) {
	route, _ := ctx.Value(providerMediaKey{}).(mediaRoute)
	if route.key == "" {
		return func() {}, nil
	}
	if err := e.providerRefusal(route); err != nil {
		return nil, err
	}
	done, err := e.providerMedia.requests.acquire(ctx, route.key, urgent, stop)
	if err != nil {
		return nil, err
	}
	if err := e.providerRefusal(route); err != nil {
		done()
		return nil, err
	}
	return done, nil
}

// UnreachableRelease reports when none of the configured delivery services
// can currently serve a torrent. Cache hints are advisory, so a healthy
// service still gets its normal chance to serve the release.
func (s *Service) UnreachableRelease(rel core.Release) error {
	if s == nil || rel.Protocol != core.ProtocolTorrent {
		return nil
	}
	_, err := s.mediaAvailableEntries(s.active())
	return err
}

func (s *Service) mediaAvailableEntries(entries []*entry) ([]*entry, error) {
	var earliest error
	available := make([]*entry, 0, len(entries))
	for _, entry := range entries {
		err := s.checkMediaPaused(entry.config().ID, "")
		if errors.Is(err, ErrProviderMediaRefused) {
			if earliest == nil || core.SourceRetryAt(err).Before(core.SourceRetryAt(earliest)) {
				earliest = err
			}
			continue
		}
		available = append(available, entry)
	}
	if len(available) == 0 {
		return nil, earliest
	}
	return available, nil
}

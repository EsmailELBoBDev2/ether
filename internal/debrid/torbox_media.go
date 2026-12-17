package debrid

import (
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/retryafter"
)

const (
	// 240 requests per minute leaves room below the measured limit of 300.
	torBoxRequestGap = 250 * time.Millisecond
	// A request-rate lockout was observed to last 60–67 minutes.
	torBoxHostCooldown = 67 * time.Minute
)

type torBoxHostThrottle struct {
	origin string
	until  time.Time
}

func (e *torBoxHostThrottle) Error() string {
	return fmt.Sprintf("TorBox download host asked Ether to try again at %s: %v",
		e.until.UTC().Format("2006-01-02 15:04:05 MST"), ErrRateLimited)
}

func (e *torBoxHostThrottle) RetryAt() time.Time { return e.until }
func (e *torBoxHostThrottle) Unwrap() []error {
	return []error{
		core.ErrSourceUnavailable,
		ErrRateLimited,
		&core.DebridThrottleError{Provider: "TorBox download host", Until: e.until},
	}
}

type torBoxMediaBudget struct {
	mu        sync.Mutex
	hosts     map[string]*torBoxMediaHost
	nextSweep time.Time
}

type torBoxMediaHost struct {
	next, pausedUntil time.Time
	waiters           []*http.Request
	changed           chan struct{}
}

func (h *torBoxMediaHost) signal() {
	close(h.changed)
	h.changed = make(chan struct{})
}

func torBoxPlayback(req *http.Request) bool {
	ctx := req.Context()
	// Discovery probes recover a route for an active stream. Give them the
	// same place in the host queue as playback, while keeping the request gap.
	return ctx.Value(hedgeDialKey{}) == nil && ctx.Value(speedDialKey{}) == nil &&
		gateUrgent(ctx) && (providerPlayback(ctx) || ctx.Value(edgeDiscoveryKey{}) != nil)
}

// Waiters share a single clock per hostname across accounts and transports.
// Recheck priority before each admission because a waiting prefetch can be
// promoted when a viewer needs its range.
func (b *torBoxMediaBudget) admit(req *http.Request, host, origin string, now func() time.Time) (*torBoxMediaHost, error) {
	ctx := req.Context()
	b.mu.Lock()
	wall := time.Now()
	if !wall.Before(b.nextSweep) {
		clock := now()
		for k, h := range b.hosts {
			if len(h.waiters) == 0 && !wall.Before(h.next) && !clock.Before(h.pausedUntil) {
				delete(b.hosts, k)
			}
		}
		b.nextSweep = wall.Add(time.Minute)
	}
	h := b.hosts[host]
	if h == nil {
		if b.hosts == nil {
			b.hosts = make(map[string]*torBoxMediaHost)
		}
		h = &torBoxMediaHost{changed: make(chan struct{})}
		b.hosts[host] = h
	}
	h.waiters = append(h.waiters, req)
	defer func() {
		i := slices.Index(h.waiters, req)
		h.waiters = slices.Delete(h.waiters, i, i+1)
		h.signal()
		b.mu.Unlock()
	}()
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if now().Before(h.pausedUntil) {
			return nil, &torBoxHostThrottle{origin, h.pausedUntil}
		}
		if expired, ok := ctx.Value(linkExpiredKey{}).(func() bool); ok && expired() {
			return nil, errLinkExpired
		}
		wall = time.Now()
		wait := h.next.Sub(wall)
		if wait <= 0 {
			first := h.waiters[0]
			for _, waiter := range h.waiters {
				if torBoxPlayback(waiter) {
					first = waiter
					break
				}
			}
			if first == req {
				h.next = wall.Add(torBoxRequestGap)
				return h, nil
			}
			// Another waiter has priority. Its departure will wake us.
			wait = torBoxRequestGap
		}
		changed := h.changed
		b.mu.Unlock()
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
		case <-changed:
		case <-timer.C:
		}
		timer.Stop()
		b.mu.Lock()
	}
}

func torBoxMediaHostKey(u *url.URL) string {
	return strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
}

func (b *torBoxMediaBudget) paused(raw string, now time.Time) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	h := b.hosts[torBoxMediaHostKey(u)]
	return h != nil && now.Before(h.pausedUntil)
}

func (b *torBoxMediaBudget) client(hc *http.Client, now func() time.Time) *http.Client {
	// Keep the existing transports and their pools. The wrapper sees each
	// redirect hop before the guard rewrites addresses for safe dialing.
	client := *hc
	next := hc.Transport
	if next == nil {
		next = http.DefaultTransport
	}
	client.Transport = torBoxMediaTransport{b, next, now}
	return &client
}

type torBoxMediaTransport struct {
	budget *torBoxMediaBudget
	next   http.RoundTripper
	now    func() time.Time
}

func (t torBoxMediaTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	host := torBoxMediaHostKey(req.URL)
	origin := (&url.URL{Scheme: req.URL.Scheme, Host: req.URL.Host}).String()
	b := t.budget
	h, err := b.admit(req, host, origin, t.now)
	if err != nil {
		return nil, err
	}
	resp, err := t.next.RoundTrip(req)
	if err != nil || resp.StatusCode != http.StatusTooManyRequests {
		return resp, err
	}

	now := t.now()
	delay, ok := retryafter.Parse(resp.Header.Get("Retry-After"), now, 0)
	if !ok {
		delay = torBoxHostCooldown
	}
	until := now.Add(delay)
	b.mu.Lock()
	// Sweep can retire a host while a very long request is in flight.
	// Apply its response to whichever state currently owns the hostname.
	if current := b.hosts[host]; current != nil {
		h = current
	} else {
		b.hosts[host] = h
	}
	if h.pausedUntil.After(until) {
		until = h.pausedUntil
	}
	h.pausedUntil = until
	h.signal()
	b.mu.Unlock()
	resp.Body.Close()
	return nil, &torBoxHostThrottle{origin, until}
}

func (e *Engine) doMediaRequest(hc *http.Client, req *http.Request) (*http.Response, error) {
	if route, _ := req.Context().Value(providerMediaKey{}).(mediaRoute); route.key == config.DebridTorBox {
		return e.torBoxMedia.client(hc, e.now).Do(req)
	}
	return hc.Do(req)
}

func (e *Engine) torBoxHostPaused(provider, raw string) bool {
	return e.mediaRoute(provider).key == config.DebridTorBox && e.torBoxMedia.paused(raw, e.now())
}

package debrid

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/retryafter"
)

// A request-rate lockout was observed to last 60–67 minutes.
const torBoxHostCooldown = 67 * time.Minute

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
	return []error{core.ErrSourceUnavailable, ErrRateLimited}
}

type torBoxMediaBudget struct {
	mu     sync.Mutex
	paused map[string]time.Time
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
	host := strings.ToLower(strings.TrimSuffix(req.URL.Hostname(), "."))
	origin := (&url.URL{Scheme: req.URL.Scheme, Host: req.URL.Host}).String()
	b := t.budget
	b.mu.Lock()
	until := b.paused[host]
	b.mu.Unlock()
	if t.now().Before(until) {
		return nil, &torBoxHostThrottle{origin, until}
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
	until = now.Add(delay)
	b.mu.Lock()
	if b.paused == nil {
		b.paused = make(map[string]time.Time)
	}
	for h, at := range b.paused {
		if !now.Before(at) {
			delete(b.paused, h)
		}
	}
	if old := b.paused[host]; old.After(until) {
		until = old
	}
	b.paused[host] = until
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

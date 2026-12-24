package debrid

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
)

func TestTorBoxHostAdmissionGivesPlaybackTheNextSlot(t *testing.T) {
	const host = "nexus.example"
	const origin = "https://" + host
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	h := &torBoxMediaHost{next: time.Now().Add(time.Hour), changed: make(chan struct{})}
	b := &torBoxMediaBudget{hosts: map[string]*torBoxMediaHost{host: h}}
	type result struct {
		request *http.Request
		err     error
	}
	results := make(chan result, 2)
	start := func(ctx context.Context) *http.Request {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, origin+"/file", nil)
		if err != nil {
			t.Fatal(err)
		}
		go func() {
			_, err := b.admit(req, host, origin, time.Now)
			results <- result{req, err}
		}()
		return req
	}
	waitForQueue := func(n int) {
		t.Helper()
		tick := time.NewTicker(time.Millisecond)
		defer tick.Stop()
		for {
			b.mu.Lock()
			waiting := len(h.waiters)
			b.mu.Unlock()
			if waiting == n {
				return
			}
			select {
			case <-ctx.Done():
				t.Fatalf("queued %d requests, want %d", waiting, n)
			case <-tick.C:
			}
		}
	}

	background := start(core.WithUnattendedMedia(ctx))
	waitForQueue(1)
	playback := start(ctx)
	waitForQueue(2)

	b.mu.Lock()
	h.next = time.Time{}
	h.signal()
	b.mu.Unlock()

	for _, want := range []*http.Request{playback, background} {
		select {
		case got := <-results:
			if got.err != nil || got.request != want {
				t.Fatalf("admission = %p, %v; want %p admitted", got.request, got.err, want)
			}
		case <-ctx.Done():
			t.Fatal("timed out waiting for admission")
		}
	}
}

// A refusal without a time stops background work for the whole assumed
// lockout. A viewer's read may ask in between, one for everybody, and its
// answer ends the pause. A time TorBox named itself is kept by all.
func TestTorBoxViewerAsksDuringAssumedPause(t *testing.T) {
	clock := &testClock{t: time.Now()}
	b := &torBoxMediaBudget{}
	var sent int
	refuse, retryAfter := true, ""
	client := b.client(&http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		sent++
		resp := &http.Response{Request: req, StatusCode: http.StatusPartialContent, Header: make(http.Header), Body: http.NoBody}
		if refuse {
			resp.StatusCode = http.StatusTooManyRequests
			if retryAfter != "" {
				resp.Header.Set("Retry-After", retryAfter)
			}
		}
		return resp, nil
	})}, clock.now, false, nil)
	viewer, background := t.Context(), core.WithUnattendedMedia(t.Context())
	read := func(what string, ctx context.Context, wantSent, wantServed bool) {
		t.Helper()
		before := sent
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://nexus.example/file", nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := client.Do(req)
		if err == nil {
			resp.Body.Close()
		}
		if (sent > before) != wantSent || (err == nil) != wantServed {
			t.Fatalf("%s: sent %v, served %v (%v); want %v, %v", what, sent > before, err == nil, err, wantSent, wantServed)
		}
	}

	read("the first refusal", background, true, false)
	read("a viewer right after it", viewer, false, false)
	clock.add(torBoxAssumedRetry + time.Second)
	read("background work half a minute later", background, false, false)
	read("a viewer half a minute later", viewer, true, false)
	read("the next viewer", viewer, false, false)
	clock.add(torBoxAssumedRetry + time.Second)
	refuse = false
	read("a viewer when TorBox serves again", viewer, true, true)
	read("background work after that", background, true, true)

	refuse, retryAfter = true, "300"
	read("a refusal for five minutes", viewer, true, false)
	clock.add(torBoxAssumedRetry + time.Second)
	read("a viewer during a named pause", viewer, false, false)

	retryAfter = ""
	clock.add(5 * time.Minute)
	read("a refusal without a time", background, true, false)
	clock.add(torBoxAssumedRetry + time.Second)
	retryAfter = "300"
	read("a viewer who is told five minutes", viewer, true, false)
	clock.add(5*time.Minute + time.Second)
	refuse = false
	read("background work once those are over", background, true, true)
}

// A read that was sent before the refusal does not end the assumed pause.
func TestTorBoxEarlierReadKeepsAssumedPause(t *testing.T) {
	h := &torBoxMediaHost{pausedUntil: time.Now().Add(time.Hour), retryAt: time.Now().Add(time.Minute), changed: make(chan struct{})}
	b := &torBoxMediaBudget{hosts: map[string]*torBoxMediaHost{"nexus.example": h}}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://nexus.example/file", nil)
	if err != nil {
		t.Fatal(err)
	}
	b.answered("nexus.example", req)
	if !b.paused("https://nexus.example/file", time.Now()) {
		t.Fatal("an earlier read ended the pause")
	}
}

// A refusal says in the log who sent the last minute's requests to the host,
// without the link.
func TestTorBoxRefusalNamesReaders(t *testing.T) {
	r := newEngineRigWithProvider(t, 4<<20, -1, "torbox")
	var logged bytes.Buffer
	r.eng.torBoxMedia.log = slog.New(slog.NewTextHandler(&logged, nil))
	p, err := DecodePayload(r.pl)
	if err != nil {
		t.Fatal(err)
	}
	src, err := r.eng.Open(t.Context(), r.rel.ID, r.pl)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	read := func(reader string, block int64) {
		_, _ = src.(core.PrefetchReaderAt).ReadAtPrefetchContext(core.WithReadOrigin(t.Context(), reader, "test"), make([]byte, 100), block*testBlock)
	}
	read("loudness", 1)
	read("playback.version_header", 3)
	read("loudness", 5)
	r.media.mu.Lock()
	r.media.status[p.URL[strings.LastIndex(p.URL, "/")+1:]] = http.StatusTooManyRequests
	r.media.mu.Unlock()
	read("loudness", 7)
	line := logged.String()
	for _, want := range []string{"refused a read", "reader=loudness", `requests_last_minute="loudness 3, playback.version_header 1"`, "named=false", "region=unknown", "pause=1h7m0s"} {
		if !strings.Contains(line, want) {
			t.Errorf("no %s in %s", want, line)
		}
	}
	if u, _ := url.Parse(p.URL); strings.Contains(line, u.Path) || strings.Contains(line, u.Hostname()) {
		t.Errorf("the log has the link or the server: %s", line)
	}
}

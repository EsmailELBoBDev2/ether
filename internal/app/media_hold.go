package app

import (
	"bufio"
	"io"
	"net"
	"net/http"
	"net/url"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/frontend"
)

// A web player ends for good on any answer of 400 or more, and asks again only
// when a request gets none (Jellyfin Web destroys its player on a 503 as on a
// 404). So while a play may still go on (taken over just now, its converting
// server leaving, this server draining or starting, the database out of reach)
// a request for a piece of it gets no answer: it is asked again here until
// there is one. A play that is over is answered at once, with its 4xx.
//
// Nothing at all is sent while waiting. The player's own time limit then ends a
// wait that is too long for it and it asks again; hls.js never gives up on a
// time limit. Headers would not move that limit (Chrome shows them only with
// the first byte of the body), and a body cut short does end the player.
const (
	// A player without a time limit of its own gets the 503 after this long.
	mediaHoldLimit = time.Minute
	// hls.js asks for a master three times, 20 s each, and then says nothing
	// and waits for ever. Before that it is better told the truth. Only a
	// master that was never answered: a channel's is also its running list,
	// which the player goes on asking for.
	mediaHoldMaster  = 55 * time.Second
	mediaHoldMasters = 4096
	// An app that asks for one thing again and again does not pile up.
	mediaHoldPerPath = 4
	mediaHoldAtOnce  = 512
	// A held answer is kept to be given later; it is a line of text.
	mediaHoldBody = 4 << 10
)

type mediaHold struct {
	next          http.Handler
	limit, master time.Duration
	// closed ends the waiting: this server takes no connections any more.
	closed chan struct{}

	mu      sync.Mutex
	waiting map[string]int
	total   int
	// masters is, by address, since when a master is waited for; zero once it
	// has been answered.
	masters map[string]time.Time
}

// holdPlayMedia has srv hold the requests for the pieces of a play.
func holdPlayMedia(srv *http.Server) *mediaHold {
	h := newMediaHold(srv.Handler)
	srv.Handler = h
	// Run once srv has closed its listeners.
	srv.RegisterOnShutdown(sync.OnceFunc(func() { close(h.closed) }))
	return h
}

func newMediaHold(next http.Handler) *mediaHold {
	return &mediaHold{next: next, limit: mediaHoldLimit, master: mediaHoldMaster, closed: make(chan struct{}), waiting: map[string]int{}, masters: map[string]time.Time{}}
}

// playMedia is a request for a playlist, a piece or captions, straight from an
// app. A server that passes a request on to another one holds it itself.
func playMedia(r *http.Request) bool {
	if r.Method != http.MethodGet && r.Method != http.MethodHead || r.Header.Get(core.DeliveryHopHeader) != "" {
		return false
	}
	p := strings.ToLower(r.URL.Path)
	if strings.HasPrefix(p, "/ether/") {
		return false
	}
	switch path.Ext(p) {
	case ".m3u8", ".mpd", ".ts", ".m4s", ".mp4", ".m4a", ".aac", ".vtt", ".webvtt", ".srt", ".ass":
		return true
	}
	return false
}

func (h *mediaHold) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !playMedia(r) {
		h.next.ServeHTTP(w, r)
		return
	}
	var limit <-chan time.Time
	for pause := 100 * time.Millisecond; ; pause = min(2*pause, time.Second) {
		answer := &waitedAnswer{w: w, header: w.Header().Clone()}
		h.next.ServeHTTP(answer, r.Clone(r.Context()))
		master := strings.EqualFold(path.Base(r.URL.Path), "master.m3u8")
		if !answer.held {
			if master && answer.status < http.StatusBadRequest {
				h.answered(r.URL.Path)
			}
			answer.finish()
			return
		}
		if limit == nil {
			if !h.enter(r.URL.Path) {
				answer.deliver()
				return
			}
			defer h.leave(r.URL.Path)
			wait := h.limit
			if master {
				wait = min(wait, h.masterWait(r.URL.Path))
			}
			t := time.NewTimer(wait)
			defer t.Stop()
			limit = t.C
		}
		// An answer that failed to come may have closed the way for writing.
		_ = http.NewResponseController(w).SetWriteDeadline(time.Time{})
		select {
		case <-r.Context().Done():
			// The app has gone. Sending nothing is not sending an empty 200.
			panic(http.ErrAbortHandler)
		case <-h.closed:
			// The same address again, on a connection to a server that stays.
			// Named by its last part, so that a prefix a proxy took off stays.
			again := url.URL{Path: "./" + path.Base(r.URL.Path), RawQuery: r.URL.RawQuery}
			w.Header().Set("Connection", "close")
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("Location", again.String())
			w.WriteHeader(http.StatusTemporaryRedirect)
			return
		case <-limit:
			answer.deliver()
			return
		case <-time.After(pause):
		}
	}
}

// masterWait is how much longer the master at address may be waited for.
func (h *mediaHold) masterWait(address string) time.Duration {
	h.mu.Lock()
	defer h.mu.Unlock()
	since, known := h.masters[address]
	if !known {
		since = time.Now()
		h.note(address, since)
	}
	if since.IsZero() {
		return h.limit
	}
	left := h.master - time.Since(since)
	if left <= 0 {
		delete(h.masters, address) // the next one to ask starts anew
	}
	return max(left, 0)
}

func (h *mediaHold) answered(address string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.note(address, time.Time{})
}

func (h *mediaHold) note(address string, since time.Time) {
	if len(h.masters) >= mediaHoldMasters {
		clear(h.masters)
	}
	h.masters[address] = since
}

func (h *mediaHold) enter(key string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.total >= mediaHoldAtOnce || h.waiting[key] >= mediaHoldPerPath {
		return false
	}
	h.total++
	h.waiting[key]++
	return true
}

func (h *mediaHold) leave(key string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.total--
	if h.waiting[key]--; h.waiting[key] == 0 {
		delete(h.waiting, key)
	}
}

// waitedAnswer passes an answer through unless it is one to wait out: a 503 that
// names no reason, or that says the play's server does not answer. A 503 with
// any other reason (still preparing, no free place, too busy) is for the app,
// which knows what to do with it.
type waitedAnswer struct {
	w      http.ResponseWriter
	header http.Header
	status int
	held   bool
	body   []byte
}

func (a *waitedAnswer) Header() http.Header {
	if a.status != 0 && !a.held {
		return a.w.Header() // trailers
	}
	return a.header
}

func (a *waitedAnswer) WriteHeader(code int) {
	if a.status != 0 || code < http.StatusOK && code != http.StatusSwitchingProtocols {
		return
	}
	a.status = code
	why := a.header.Get("X-Ether-Media-Error")
	if code == http.StatusServiceUnavailable && (why == "" || why == frontend.SessionServerGoneCode) {
		a.held = true
		return
	}
	a.copyHeader()
	a.w.WriteHeader(code)
}

func (a *waitedAnswer) copyHeader() {
	to := a.w.Header()
	clear(to)
	for name, values := range a.header {
		to[name] = values
	}
}

func (a *waitedAnswer) Write(p []byte) (int, error) {
	a.WriteHeader(http.StatusOK)
	if a.held {
		a.body = append(a.body, p[:min(len(p), mediaHoldBody-len(a.body))]...)
		return len(p), nil
	}
	return a.w.Write(p)
}

// ReadFrom keeps a file sent by the kernel.
func (a *waitedAnswer) ReadFrom(src io.Reader) (int64, error) {
	a.WriteHeader(http.StatusOK)
	if a.held {
		return io.Copy(struct{ io.Writer }{a}, src)
	}
	return io.Copy(a.w, src)
}

func (a *waitedAnswer) Flush() {
	a.WriteHeader(http.StatusOK)
	if !a.held {
		_ = http.NewResponseController(a.w).Flush()
	}
}

// Hijack is here so that wrappers above still see a whole HTTP/1 writer and
// keep its ReadFrom.
func (a *waitedAnswer) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	return http.NewResponseController(a.w).Hijack()
}

// Unwrap lets a handler set a deadline on the connection.
func (a *waitedAnswer) Unwrap() http.ResponseWriter { return a.w }

// finish keeps the headers of an answer that wrote nothing.
func (a *waitedAnswer) finish() {
	if a.status == 0 {
		a.copyHeader()
	}
}

// deliver gives the held answer after all.
func (a *waitedAnswer) deliver() {
	a.copyHeader()
	a.w.WriteHeader(a.status)
	_, _ = a.w.Write(a.body)
}

package playback

import (
	"context"
	"net/http"
	"sync"
	"time"
)

// stallWriter arms a fresh write deadline on the underlying connection
// before every Write. The servers deliberately have no WriteTimeout (a
// direct-play response can last hours), so without this a client that
// stops reading blocks Write forever, pinning the generation's reference
// and with it the Usenet source. With it a stalled client errors out after
// timeout of no progress, while a slow but moving one is never cut off.
type stallWriter struct {
	http.ResponseWriter
	rc      *http.ResponseController
	timeout time.Duration
	ctx     context.Context
	mu      sync.Mutex
	writing bool
	failed  bool
}

// newStallWriter wraps w; timeout <= 0 returns w unchanged.
func newStallWriter(w http.ResponseWriter, timeout time.Duration) http.ResponseWriter {
	if timeout <= 0 {
		return w
	}
	return &stallWriter{ResponseWriter: w, rc: http.NewResponseController(w), timeout: timeout}
}

// newSessionRangeWriter gives the entire range the lifetime of its session
// while allowing a direct range to survive a compatible generation change.
func newSessionRangeWriter(w http.ResponseWriter, request, session context.Context, timeout time.Duration) (http.ResponseWriter, context.Context, func()) {
	if session == nil {
		return newStallWriter(w, timeout), request, func() {}
	}
	ctx, cancel := context.WithCancel(request)
	sw := &stallWriter{ResponseWriter: w, rc: http.NewResponseController(w), timeout: timeout, ctx: ctx}
	done := make(chan struct{})
	stop := context.AfterFunc(session, func() {
		cancel()
		sw.mu.Lock()
		// Cancel a blocked write without cutting off a status response from
		// a handler that stopped its own session after a source failure.
		if sw.writing {
			_ = sw.rc.SetWriteDeadline(time.Now())
		}
		sw.mu.Unlock()
		close(done)
	})
	if session.Err() != nil {
		cancel()
	}
	return sw, ctx, func() {
		if !stop() {
			<-done
		}
		cancel()
	}
}

func (w *stallWriter) WriteHeader(status int) {
	w.mu.Lock()
	w.failed = status >= http.StatusBadRequest
	w.mu.Unlock()
	w.ResponseWriter.WriteHeader(status)
}

func (w *stallWriter) arm() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.failed && w.ctx != nil && w.ctx.Err() != nil {
		return w.ctx.Err()
	}
	if w.timeout > 0 {
		_ = w.rc.SetWriteDeadline(time.Now().Add(w.timeout))
	}
	w.writing = !w.failed
	return nil
}

func (w *stallWriter) finishWrite() {
	w.mu.Lock()
	w.writing = false
	w.mu.Unlock()
}

func (w *stallWriter) Write(p []byte) (int, error) {
	if err := w.arm(); err != nil {
		return 0, err
	}
	defer w.finishWrite()
	return w.ResponseWriter.Write(p)
}

func (w *stallWriter) Flush() {
	if w.arm() == nil {
		defer w.finishWrite()
		_ = w.rc.Flush()
	}
}

// Unwrap lets http.ResponseController reach the real response.
func (w *stallWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

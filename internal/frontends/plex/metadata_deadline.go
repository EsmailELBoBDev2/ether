package plex

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/braedonsaunders/ether/internal/frontend"
)

// Give metadata (including authentication and rendering) a total budget.
// A context cancels SQLite lock waits, but it cannot interrupt a blocked OS
// call. TimeoutHandler can still reply, and the slot follows the actual
// handler so stuck calls cannot accumulate unboundedly.
func boundedMetadataReads(next http.Handler) http.Handler {
	const budget = 15 * time.Second
	const maxInFlight = 64
	active := make(chan struct{}, maxInFlight)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		parent := r.Context()
		if metadataPublicationRead(r) {
			select {
			case active <- struct{}{}:
				defer func() { <-active }()
				next.ServeHTTP(w, r)
			default:
				writeHTTPError(w, http.StatusServiceUnavailable)
			}
			return
		}
		deadline := time.Now().Add(budget)
		if earlier, ok := parent.Deadline(); ok && earlier.Before(deadline) {
			deadline = earlier
		}
		handler := http.TimeoutHandler(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			select {
			case active <- struct{}{}:
				defer func() { <-active }()
			default:
				writeHTTPError(w, http.StatusServiceUnavailable)
				return
			}
			ctx, cancel := context.WithDeadline(parent, deadline)
			defer cancel()
			next.ServeHTTP(w, req.WithContext(ctx))
		}), time.Until(deadline), http.StatusText(http.StatusServiceUnavailable))
		// A disconnected client still cancels the inner handler, letting it
		// record the cancelled request. Only the hard deadline cuts off our
		// wait for that cleanup, so it also covers a stuck driver call.
		handler.ServeHTTP(w, r.WithContext(context.WithoutCancel(parent)))
	})
}

// Direct page opens can need a catalogue publication before they have
// anything to render. Keep admission bounded and use the request's context
// for the wait. Auxiliary metadata routes retain their short read budget.
func metadataPublicationRead(r *http.Request) bool {
	key := strings.TrimPrefix(r.URL.Path, "/library/metadata/")
	if strings.HasPrefix(key, "plex:/") {
		return true
	}
	_, tail, hasTail := strings.Cut(key, "/")
	return !hasTail || tail == "children" || tail == "allLeaves" || tail == "grandchildren"
}

func isMetadataRead(r *http.Request) bool {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		return false
	}
	key, ok := strings.CutPrefix(r.URL.Path, "/library/metadata/")
	if !ok {
		return false
	}
	if strings.HasPrefix(key, "plex:/") {
		return true
	}
	_, tail, child := strings.Cut(key, "/")
	if !child {
		return key != ""
	}
	switch tail {
	case "tree", "children", "allLeaves", "grandchildren", "related", "similar", "onDeck", "parent", "grandparent":
		return true
	}
	return false
}

func (s *Server) warnEnrichment(ctx context.Context, pr *Request, stage string, start time.Time, err error) {
	if pr.enrichment != nil {
		pr.enrichment.partial.Store(true)
	}
	// One partial signal: a home row rendered without viewer state must not
	// be cached as a complete Home page either.
	frontend.ReportHomeWorkPending(ctx)
	if pr.enrichmentOptional && (errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled)) {
		return
	}
	s.log.WarnContext(ctx, stage, "path", pr.path, "elapsed_ms", time.Since(start).Milliseconds(), "err", err)
}

// A detail response drives resume and stream selection for the requested item.
// If required state is unknown, the page is served uncached and logged.
func (pr *Request) requireEnrichment(key frontend.RatingKey) {
	if pr.enrichment != nil && !pr.enrichmentOptional && key != 0 && key == pr.catalogueDetailKey {
		pr.enrichment.unavailable.Store(true)
	}
}

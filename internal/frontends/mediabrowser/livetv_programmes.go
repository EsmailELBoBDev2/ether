package mediabrowser

import (
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/braedonsaunders/ether/internal/frontend"
	"github.com/braedonsaunders/ether/internal/frontend/kit/authhdr"
	"github.com/braedonsaunders/ether/internal/frontend/kit/route"
)

const (
	mediaBrowserGuideHorizon  = 14 * 24 * time.Hour
	mediaBrowserGuidePageSize = 1000
)

func programmeGuideQuery(r *http.Request, now time.Time) (frontend.LiveGuidePageQuery, error) {
	q := frontend.LiveGuidePageQuery{
		LiveGuideQuery: frontend.LiveGuideQuery{From: now, Until: now.Add(24 * time.Hour), Device: device(r)},
		Filter:         programmeCategories(r),
	}
	for _, field := range []struct {
		name string
		dest *time.Time
	}{
		{"MinStartDate", &q.Filter.MinStart}, {"MaxStartDate", &q.Filter.MaxStart},
		{"MinEndDate", &q.Filter.MinEnd}, {"MaxEndDate", &q.Filter.MaxEnd},
	} {
		values := route.Query(r.URL.Query(), field.name)
		switch len(values) {
		case 0:
		case 1:
			t, err := time.Parse(time.RFC3339, values[0])
			if err != nil {
				return q, frontend.ErrLiveGuideQuery
			}
			*field.dest = t
		default:
			return q, frontend.ErrLiveGuideQuery
		}
	}
	f := q.Filter
	if (!f.MaxStart.IsZero() && f.MaxStart.Before(f.MinStart)) ||
		(!f.MaxEnd.IsZero() && f.MaxEnd.Before(f.MinEnd)) {
		return q, frontend.ErrLiveGuideQuery
	}
	switch {
	case !f.MinStart.IsZero():
		q.From = f.MinStart
	case !f.MinEnd.IsZero():
		q.From = f.MinEnd
	}
	switch {
	case !f.MaxStart.IsZero():
		q.Until = f.MaxStart
	case !f.MaxEnd.IsZero():
		q.Until = f.MaxEnd
	}
	if q.Until.Before(q.From) || q.Until.Sub(q.From) > mediaBrowserGuideHorizon ||
		(q.Until.Equal(q.From) && f.MaxStart.IsZero() && f.MaxEnd.IsZero()) {
		return q, frontend.ErrLiveGuideQuery
	}
	// The host scans a half-open overlap window. Preserve equality at wire
	// bounds, then independently match start and end dates in the host scan.
	if f.MinStart.IsZero() && !f.MinEnd.IsZero() {
		q.From = q.From.Add(-time.Nanosecond)
	}
	if !f.MaxStart.IsZero() || !f.MaxEnd.IsZero() {
		q.Until = q.Until.Add(time.Nanosecond)
	}
	return q, nil
}

func writeGuideQueryError(w http.ResponseWriter, err error) {
	if errors.Is(err, frontend.ErrLiveGuideQuery) {
		http.Error(w, "Bad Request", http.StatusBadRequest)
		return
	}
	w.Header().Set("Retry-After", "1")
	http.Error(w, "Unavailable", http.StatusServiceUnavailable)
}

func programmeStartIndex(r *http.Request) int {
	if values := route.Query(r.URL.Query(), "StartIndex"); len(values) == 1 {
		if n, err := strconv.Atoi(values[0]); err == nil {
			return max(0, n)
		}
	}
	return 0
}

func (i *instance) writeProgrammePages(w http.ResponseWriter, r *http.Request, viewer *frontend.Viewer, q frontend.LiveGuidePageQuery, limit int) {
	pager, ok := i.host.LiveTV.(frontend.LiveGuidePager)
	if !ok {
		writeGuideQueryError(w, frontend.ErrNotAvailable)
		return
	}
	offset := programmeStartIndex(r)
	limit = queryInt(r, "Limit", limit)
	if limit == 0 {
		limit = -1
	}

	items := []any{}
	total, skip, remaining := 0, offset, limit
	token := authhdr.MediaBrowserToken(r)
	for from := q.From; from.Before(q.Until); {
		window := q
		window.From, window.Until = from, q.Until
		if q.Until.Sub(from) > frontend.MaxLiveGuideSpan {
			window.Until = from.Add(frontend.MaxLiveGuideSpan)
		}
		if from.After(q.From) && from.After(window.Filter.MinStart) {
			// A programme spanning a split belongs to the first window that
			// overlaps it. Its start time keeps it out of subsequent windows.
			window.Filter.MinStart = from
		}
		window.Offset = skip
		window.CountOnly = remaining == 0
		for {
			window.Limit = mediaBrowserGuidePageSize
			if remaining > 0 {
				window.Limit = min(window.Limit, remaining)
			}
			page, err := pager.GuidePage(r.Context(), viewer, window)
			if err != nil {
				writeGuideQueryError(w, err)
				return
			}
			if window.Snapshot == "" {
				total += page.Total
				skip = max(0, skip-page.Total)
			}
			for _, p := range page.Items {
				if item, ok := i.programmeDTO(r, token, p, page.Channels[p.ChannelID]); ok {
					items = append(items, item)
				}
			}
			if remaining > 0 {
				remaining -= len(page.Items)
			}
			if !page.More || remaining == 0 {
				break
			}
			if page.Snapshot == "" || len(page.Items) == 0 {
				writeGuideQueryError(w, frontend.ErrLiveGuideStale)
				return
			}
			window.Offset += len(page.Items)
			window.Snapshot = page.Snapshot
		}
		from = window.Until
	}
	if q.StopAtLimit {
		total = 0
	}
	jsonReply(w, i.queryResult(items, total, offset))
}

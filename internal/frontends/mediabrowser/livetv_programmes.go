package mediabrowser

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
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
			value := strings.TrimSpace(values[0])
			t, err := time.Parse(time.RFC3339, value)
			if err != nil {
				// Jellyfin treats an ISO timestamp without an offset as UTC.
				t, err = time.Parse("2006-01-02T15:04:05", value)
			}
			if err != nil {
				return q, frontend.ErrLiveGuideQuery
			}
			*field.dest = t
		default:
			return q, frontend.ErrLiveGuideQuery
		}
	}
	for _, field := range []struct {
		name string
		dest **bool
	}{{"IsAiring", &q.Filter.IsAiring}, {"HasAired", &q.Filter.HasAired}} {
		value, present, valid := route.SingleQuery(r.URL.Query(), field.name)
		if !valid {
			return q, frontend.ErrLiveGuideQuery
		}
		if present {
			flag, err := strconv.ParseBool(value)
			if err != nil {
				return q, frontend.ErrLiveGuideQuery
			}
			*field.dest = &flag
			q.Filter.AirTime = now
		}
	}

	q.Filter.Genres = programmeQueryList(r, "Genres")
	q.Filter.GenreIDs = make(map[string]bool)
	for _, id := range programmeQueryList(r, "GenreIds") {
		q.Filter.GenreIDs[strings.ToLower(strings.ReplaceAll(id, "-", ""))] = true
	}

	f := q.Filter
	if (!f.MaxStart.IsZero() && f.MaxStart.Before(f.MinStart)) ||
		(!f.MaxEnd.IsZero() && f.MaxEnd.Before(f.MinEnd)) {
		return q, frontend.ErrLiveGuideQuery
	}
	// An overlap scan can start at either lower date bound and end at either
	// upper bound. Use the narrowest window that can contain matches.
	from, until := f.MinStart, f.MaxStart
	if !f.MinEnd.IsZero() && (from.IsZero() || f.MinEnd.After(from)) {
		from = f.MinEnd.Add(-time.Nanosecond)
	}
	if !f.MaxEnd.IsZero() && (until.IsZero() || f.MaxEnd.Before(until)) {
		until = f.MaxEnd
	}
	if f.HasAired != nil && *f.HasAired && (until.IsZero() || now.Before(until)) {
		until = now
	}
	if from.IsZero() {
		from = now
		if (f.IsAiring != nil && *f.IsAiring) || (f.HasAired != nil && !*f.HasAired) {
			from = from.Add(-time.Nanosecond)
		}
		if !until.IsZero() && !until.After(now) {
			from = until.Add(-24 * time.Hour)
		}
	}
	if until.IsZero() {
		until = maxTime(from, now).Add(24 * time.Hour)
	} else {
		until = until.Add(time.Nanosecond)
	}
	if until.Sub(from) > mediaBrowserGuideHorizon+2*time.Nanosecond {
		return q, frontend.ErrLiveGuideQuery
	}
	if f.IsAiring != nil && *f.IsAiring {
		from = maxTime(from, now.Add(-time.Nanosecond))
		if ceiling := now.Add(time.Nanosecond); ceiling.Before(until) {
			until = ceiling
		}
	}
	q.From, q.Until = from, until
	return q, nil
}

func maxTime(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

func programmeQueryList(r *http.Request, name string) []string {
	var result []string
	for _, value := range route.Query(r.URL.Query(), name) {
		for _, item := range strings.Split(value, ",") {
			if item = strings.TrimSpace(item); item != "" {
				result = append(result, item)
			}
		}
	}
	return result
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

func (i *instance) writeProgrammePages(w http.ResponseWriter, r *http.Request, viewer *frontend.Viewer, q frontend.LiveGuidePageQuery, limit int, count bool) {
	pager, ok := i.host.LiveTV.(frontend.LiveGuidePager)
	if !ok {
		writeGuideQueryError(w, frontend.ErrNotAvailable)
		return
	}
	offset := programmeStartIndex(r)

	items := []any{}
	total, skip, remaining := 0, offset, limit
	token := authhdr.MediaBrowserToken(r)
	for from := q.From; from.Before(q.Until) && (count || remaining != 0); {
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
	} else if !count {
		total = len(items)
	}
	jsonReply(w, i.queryResult(items, total, offset))
}

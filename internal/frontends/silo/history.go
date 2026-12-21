package silo

import (
	"net/http"
	"strconv"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/frontend"
	"github.com/braedonsaunders/ether/internal/frontend/kit/ids"
	"github.com/braedonsaunders/ether/internal/frontend/kit/paging"
)

// Profile > History reads GET /api/v2/history. Without it the app shows
// "item not found". Each title appears once, at its latest view, newest first.
func (i *instance) historyRoutes() error {
	return i.router.Handle("GET", "/api/v2/history", http.HandlerFunc(i.history))
}

func (i *instance) history(w http.ResponseWriter, r *http.Request) {
	v, credential, err := i.viewer(r)
	if err != nil || v == nil {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}
	src, ok := i.host.Experience.(interface{ StateSource() core.State })
	if !ok {
		http.Error(w, "Unavailable", http.StatusServiceUnavailable)
		return
	}
	store, ok := src.StateSource().(frontend.HistoryStore)
	if !ok {
		http.Error(w, "Unavailable", http.StatusServiceUnavailable)
		return
	}
	query := r.URL.Query()
	limit, err := paging.ParseLimit(query.Get("limit"), 40, 200)
	if err != nil {
		http.Error(w, "Bad Request", http.StatusBadRequest)
		return
	}
	offset, err := paging.ParseOffset(query.Get("cursor"), limit)
	if err != nil {
		http.Error(w, "Bad Request", http.StatusBadRequest)
		return
	}
	// Read raw rows past the page so repeated views of one title still fill it.
	const scan = 4
	rows, err := store.QueryHistory(r.Context(), frontend.HistoryQuery{UserID: v.ID, Offset: offset, Limit: limit*scan + 1})
	if err != nil {
		http.Error(w, "Unavailable", http.StatusServiceUnavailable)
		return
	}
	seen := map[frontend.RatingKey]bool{}
	if offset > 0 {
		// Titles already shown on earlier pages stay hidden.
		earlier, err := store.QueryHistory(r.Context(), frontend.HistoryQuery{UserID: v.ID, Limit: offset})
		if err == nil {
			for _, e := range earlier {
				seen[e.Key] = true
			}
		}
	}
	page := frontend.PersonalListPage{}
	watches := map[string]frontend.HistoryEntry{}
	consumed := 0
	for _, e := range rows {
		if len(page.Keys) >= limit {
			break
		}
		consumed++
		if seen[e.Key] {
			continue
		}
		seen[e.Key] = true
		page.Keys = append(page.Keys, e.Key)
		watches[ids.RatingKeyGUID(e.Key)] = e
	}
	more := consumed < len(rows)
	items, err := i.personalCards(r, v, credential, frontend.PersonalList("history"), page)
	if err != nil {
		http.Error(w, "Unavailable", http.StatusServiceUnavailable)
		return
	}
	for _, it := range items {
		card, ok := it.(map[string]any)
		if !ok {
			continue
		}
		id, _ := card["content_id"].(string)
		e, ok := watches[id]
		if !ok {
			continue
		}
		duration := 0.0
		if rt, ok := card["runtime"].(int); ok {
			duration = float64(rt * 60)
		}
		card["watch"] = map[string]any{
			"media_item_id":    id,
			"watched_at":       e.ViewedAt.UTC().Format(time.RFC3339),
			"duration_seconds": duration,
			"completed":        e.Completed,
		}
	}
	pageInfo := map[string]any{"has_more": more, "next_cursor": nil}
	if more {
		pageInfo["next_cursor"] = strconv.Itoa(offset + consumed)
	}
	reply(w, http.StatusOK, map[string]any{"items": items, "page": pageInfo})
}

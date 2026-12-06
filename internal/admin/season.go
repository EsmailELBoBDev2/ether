package admin

import "net/http"

// handleSeason is GET /api/season: the occasion the console shows the owner.
func (h *Handler) handleSeason(w http.ResponseWriter, r *http.Request) {
	var season any
	if h.deps.Season != nil {
		var owner int64
		if users, err := h.deps.Users.Users(r.Context()); err == nil {
			for _, u := range users {
				if u.IsOwner {
					owner = u.ID
					break
				}
			}
		}
		season = h.deps.Season(r.Context(), owner, "console")
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"season": season})
}

// handleMeSeason is GET /api/me/season: the occasion /ether/me shows the
// signed-in viewer.
func (h *Handler) handleMeSeason(w http.ResponseWriter, r *http.Request) {
	u, err := h.portalViewer(r)
	if err != nil {
		writeError(w, http.StatusUnauthorized, "unauthorized", "sign in required")
		return
	}
	var season any
	if h.deps.Season != nil {
		season = h.deps.Season(r.Context(), u.ID, "portal")
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"season": season})
}

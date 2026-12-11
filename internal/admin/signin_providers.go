package admin

import (
	"net/http"
	"slices"

	"github.com/braedonsaunders/ether/internal/admins"
	"github.com/braedonsaunders/ether/internal/config"
)

type SignInChoice struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

func (h *Handler) handleSignInProviders(w http.ResponseWriter, r *http.Request) {
	access, _ := RequestAccess(r.Context())
	if !access.Owner {
		writeError(w, http.StatusForbidden, "forbidden", "This setting is only available to the owner.")
		return
	}
	locked := slices.Contains(h.deps.Config.LockedSettings(), "signInProviders")
	if r.Method == http.MethodPut {
		if locked {
			writeError(w, http.StatusConflict, "locked", "The server configuration controls these settings.")
			return
		}
		var providers []config.SignInProvider
		if err := decodeJSON(r, &providers); err != nil {
			writeError(w, http.StatusBadRequest, "invalid", "Check the sign-in providers and their groups.")
			return
		}
		if err := config.ValidateSignInProviders(providers); err != nil {
			writeError(w, http.StatusBadRequest, "invalid", err.Error())
			return
		}
		if err := h.deps.Config.Update(func(c *config.Config) error {
			c.SignInProviders = providers
			return nil
		}); err != nil {
			writeError(w, http.StatusServiceUnavailable, "save_failed", "Could not save sign-in settings.")
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
		return
	}
	plugins := []SignInChoice{}
	if h.deps.SignInPlugins != nil {
		var err error
		plugins, err = h.deps.SignInPlugins(r.Context())
		if err != nil {
			writeError(w, http.StatusServiceUnavailable, "unavailable", "Could not load sign-in settings.")
			return
		}
	}
	viewers, err := h.storedViewers(r.Context())
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "unavailable", "Could not load sign-in settings.")
		return
	}
	type namedID struct {
		ID   int64  `json:"id"`
		Name string `json:"name"`
	}
	sources := []namedID{}
	for _, viewer := range viewers {
		if viewer.IsOwner || viewer.HasPlex || viewer.PlexID != 0 || viewer.Origin == "sign_in" || viewer.Origin == "dlna_guest" {
			continue
		}
		name := viewer.Title
		if name == "" {
			name = viewer.Username
		}
		sources = append(sources, namedID{ID: viewer.ID, Name: name})
	}
	roles := []admins.Role{}
	if h.deps.Admins != nil {
		roles, err = h.deps.Admins.Roles(r.Context())
		if err != nil {
			writeError(w, http.StatusServiceUnavailable, "unavailable", "Could not load sign-in settings.")
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"plugins": plugins, "viewers": sources, "roles": roles,
		"providers": h.deps.Config.Read().SignInProviders, "locked": locked,
	})
}

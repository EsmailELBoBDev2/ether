package vela

import (
	"net/http"
	"net/url"
	"slices"

	"github.com/braedonsaunders/ether/internal/frontend"
)

func (i *instance) warmRung(w http.ResponseWriter, r *http.Request) {
	_, s := i.session(w, r)
	if s == nil {
		return
	}
	var request struct {
		Height  *int `json:"height"`
		Variant *int `json:"variant"`
	}
	if body(r, &request) != nil || (request.Height == nil) == (request.Variant == nil) ||
		request.Height != nil && *request.Height <= 0 || request.Variant != nil && *request.Variant < 0 {
		problem(w, http.StatusBadRequest, "request", "invalid_request")
		return
	}
	ignored := func(reason string) {
		send(w, http.StatusAccepted, object{"warming": false, "reason": reason})
	}
	if !s.commandMu.TryLock() {
		ignored("warm_unavailable")
		return
	}
	defer s.commandMu.Unlock()

	s.mu.Lock()
	paths, _ := s.plan["paths"].([]object)
	path := selectedPlaybackPath(s.plan, paths)
	ladder, _ := s.plan["ladder"].([]ladderVariant)
	master, _ := path["url"].(string)
	available := s.ended.IsZero() && !s.stopping && path["adaptive"] == true && len(ladder) > 1
	s.mu.Unlock()
	if !available {
		ignored("adaptive_unavailable")
		return
	}
	index := -1
	if request.Variant != nil {
		index = *request.Variant
	} else {
		index = slices.IndexFunc(ladder, func(v ladderVariant) bool { return v.Height == *request.Height })
	}
	if index < 0 || index >= len(ladder) {
		ignored("variant_unavailable")
		return
	}
	variant := ladder[index]
	if variant.Copy {
		ignored("warm_not_needed")
		return
	}

	id := r.PathValue("id")
	hs, found := i.host.Sessions.TranscodeFor(r.Context(), id)
	warmer, supported := hs.(interface{ WarmRung(string) string })
	source, hasMaster := i.host.Sessions.(frontend.VelaMasterLadder)
	if !found || !supported || !hasMaster {
		ignored("adaptive_unavailable")
		return
	}
	u, err := url.Parse(master)
	if err != nil {
		ignored("adaptive_unavailable")
		return
	}
	current := source.VelaMasterRungs(id, hs, u.Query())
	if !slices.ContainsFunc(current, func(rung frontend.HLSRung) bool { return rung.ID == variant.id }) {
		ignored("variant_unavailable")
		return
	}
	if reason := warmer.WarmRung(variant.id); reason != "" {
		ignored(reason)
		return
	}
	send(w, http.StatusAccepted, object{"warming": true})
}

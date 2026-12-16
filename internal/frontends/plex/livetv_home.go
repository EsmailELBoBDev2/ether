package plex

import (
	"net/http"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/frontend"
	"github.com/braedonsaunders/ether/internal/frontend/kit/rowtext"
	"github.com/braedonsaunders/ether/internal/frontends/plex/model"
	"github.com/go-chi/chi/v5"
)

func (s *Server) liveHomeRows(r *http.Request, limit int) []model.Hub {
	var out []model.Hub
	pr := FromContext(r.Context())
	if !s.liveTVEnabled() {
		return nil
	}
	if source, ok := s.svc().liveTV.(frontend.LiveHomeShelves); ok {
		rows, err := source.LiveHomeShelves(r.Context(), pr.User, s.now(), min(max(limit, 1), 24))
		if err == nil {
			for _, kind := range rowtext.LiveHomeSources {
				row := rows[kind.Kind]
				if len(row.Channels) == 0 || !s.liveHomeRowEnabled(r, kind.Kind) {
					continue
				}
				out = append(out, s.liveHomeShelf(r, kind.Kind, row))
			}
		}
	}
	// The original source can still be placed in a saved Home design.
	if legacy, _ := s.liveTVHubProjection(r); legacy != nil {
		out = append(out, *legacy)
	}
	return out
}

func (s *Server) liveHomeRowEnabled(r *http.Request, id string) bool {
	pr := FromContext(r.Context())
	if gate, ok := s.recommender().(frontend.HomeRowLayoutGate); ok {
		return gate.HomeRowEnabled(withStoredPolicy(r.Context()), pr.User, s.hubContext(pr, 0), id)
	}
	return id == core.LiveHomeFavourites || id == core.LiveHomeForYou
}

func (s *Server) liveHomeShelf(r *http.Request, id string, row frontend.LiveHomeShelf) model.Hub {
	channels := make(map[string]frontend.LiveTVChannel, len(row.Channels))
	for _, c := range row.Channels {
		channels[c.ID] = c
	}
	now := s.now()
	items := make([]frontend.LiveTVProgramme, 0, len(row.Channels))
	for _, p := range row.Programmes {
		if !p.Start.After(now) && p.End.After(now) {
			items = append(items, p)
		}
	}
	titleKind := id
	if row.TrendingFallback {
		titleKind = core.LiveHomeTrending
	}
	title := rowtext.LiveHomeTitle(titleKind)
	metadata := s.liveDiscoveryToMetadata(r, items, channels)
	return model.Hub{HubIdentifier: id, Key: liveProviderPath + "/home/" + id,
		Title: rowtext.Label(title).Render(FromContext(r.Context()).RowLocale, title), Type: "mixed",
		Context: "hub.livetv." + id, Size: len(metadata), Style: "shelf", Promoted: model.Ptr(true), Metadata: metadata}
}

func (s *Server) handleLiveHomeRow(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "row")
	source, ok := s.svc().liveTV.(frontend.LiveHomeShelves)
	if !ok || !core.IsLiveHomeSource(id) || !s.liveHomeRowEnabled(r, id) {
		http.NotFound(w, r)
		return
	}
	rows, err := source.LiveHomeShelves(r.Context(), FromContext(r.Context()).User, s.now(), 50)
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	row := s.liveHomeShelf(r, id, rows[id])
	w.Header().Set("Cache-Control", "private, no-cache")
	s.write(w, r, &model.MediaContainer{Size: row.Size, Identifier: frontend.LiveTVProvider, Metadata: row.Metadata})
}

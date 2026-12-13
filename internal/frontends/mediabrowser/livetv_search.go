package mediabrowser

import (
	"github.com/braedonsaunders/ether/internal/frontend"
	"github.com/braedonsaunders/ether/internal/frontend/kit/route"
	"net/http"
	"strings"
)

func (i *instance) liveSearchItems(r *http.Request, viewer *frontend.Viewer, token, query string, catchUp bool) ([]any, error) {
	out := []any{}
	search, ok := i.host.LiveTV.(frontend.LiveTVSearch)
	if !ok {
		return out, nil
	}
	results, err := search.SearchLiveTV(r.Context(), viewer, query, 100)
	if err != nil {
		return nil, err
	}
	include := strings.ToLower(strings.Join(route.Query(r.URL.Query(), "IncludeItemTypes"), ","))
	exclude := strings.ToLower(strings.Join(route.Query(r.URL.Query(), "ExcludeItemTypes"), ","))
	wants := func(names ...string) bool {
		for _, n := range names {
			if strings.Contains(exclude, n) {
				return false
			}
		}
		if include == "" {
			return true
		}
		for _, n := range names {
			if strings.Contains(include, n) {
				return true
			}
		}
		return false
	}
	if wants("livetvchannel", "tvchannel") {
		for _, c := range results.Channels {
			if dto, ok := i.channelDTO(r, token, frontend.LiveChannel{ID: c.ID, Number: c.Number, Name: c.Name, Kind: c.Kind, Logo: c.Logo, Rating: c.Rating, Group: c.Group}); ok {
				out = append(out, dto)
			}
		}
	}
	if lib, ok := i.host.LiveTV.(frontend.CatchUpLibrary); catchUp && ok && wants("series") && strings.TrimSpace(query) != "" {
		page, err := lib.CatchUpItems(r.Context(), viewer, frontend.CatchUpQuery{Search: query, Limit: 100})
		if err != nil {
			return nil, err
		}
		for _, item := range page.Items {
			out = append(out, i.catchUpDTO(r, item, token))
		}
	}
	if wants("livetvprogram", "program") {
		for _, p := range results.Programmes {
			if dto, ok := i.programmeDTO(r, token, frontend.LiveProgramme{ID: p.ID, ChannelID: p.ChannelID, Start: p.Start, End: p.End, Title: p.Item.Title, Summary: p.Item.Summary, Rating: p.Item.Rating, EpisodeTitle: p.Item.EpisodeTitle, ShowTitle: p.Item.ShowTitle, Genres: p.Item.Genres, MediaType: p.Item.MediaType, Season: p.Item.Season, Episode: p.Item.Episode}, frontend.LiveChannel{}); ok {
				out = append(out, dto)
			}
		}
	}
	return out, nil
}

func liveSearchTypesOnly(r *http.Request) bool {
	include := route.Query(r.URL.Query(), "IncludeItemTypes")
	for _, value := range include {
		for _, kind := range splitCSV(value) {
			switch strings.ToLower(kind) {
			case "livetvchannel", "tvchannel", "livetvprogram", "program":
			default:
				return false
			}
		}
	}
	return len(include) > 0 && len(splitCSV(strings.Join(include, ","))) > 0
}

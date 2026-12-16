package plex

import (
	"net/http"

	"github.com/braedonsaunders/ether/internal/frontends/plex/model"
)

// WritePartialHome writes the empty container used when the catalogue misses
// its response budget. It carries no viewer-specific information.
func WritePartialHome(w http.ResponseWriter, r *http.Request) {
	format := model.XML
	if wantsJSON(r) {
		format = model.JSON
	}
	mc := &model.MediaContainer{}
	switch r.URL.Path {
	case "/hubs/search", "/hubs/search/voice":
		mc = emptyHubSearch()
	case "/search", "/library/search":
		mc = libraryContainer()
	case "/library/sections", "/library/sections/all":
		mc.Title1 = "Plex Library"
	}
	body, _ := model.Marshal(mc, format)
	w.Header().Set("Content-Type", format.ContentType())
	w.Header().Add("Vary", "Accept")
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(body)
	}
}

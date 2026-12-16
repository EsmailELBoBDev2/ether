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
	body, _ := model.Marshal(&model.MediaContainer{}, format)
	w.Header().Set("Content-Type", format.ContentType())
	w.Header().Add("Vary", "Accept")
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(body)
	}
}

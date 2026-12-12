package vela

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/problems"
)

func (i *instance) releaseReports(w http.ResponseWriter, r *http.Request) {
	viewer, _, err := i.viewer(r)
	if err != nil {
		fail(w, err, r)
		return
	}
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		plays, err := i.host.ViewerReports.ReportablePlays(r.Context(), viewer.ID)
		if err != nil {
			fail(w, err, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(object{"plays": plays})
		return
	}
	var in struct {
		PlayID string `json:"playId"`
		Reason string `json:"reason"`
		Note   string `json:"note"`
	}
	if body(r, &in) != nil {
		problem(w, 400, "request", "invalid_report")
		return
	}
	err = i.host.ViewerReports.ReportPlay(r.Context(), viewer, in.PlayID, in.Reason, in.Note)
	switch {
	case err == nil:
		w.WriteHeader(http.StatusNoContent)
	case errors.Is(err, problems.ErrInvalidReport):
		problem(w, 400, "request", "invalid_report")
	case errors.Is(err, core.ErrNotFound):
		problem(w, 404, "request", "play_not_found")
	case errors.Is(err, problems.ErrDuplicateReport):
		problem(w, 409, "request", "already_reported")
	case errors.Is(err, problems.ErrReportLimit):
		problem(w, 429, "request", "report_limit")
	default:
		fail(w, err, r)
	}
}

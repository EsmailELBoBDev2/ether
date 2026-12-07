package admin

import (
	"context"
	"net/http"
	"strconv"
	"time"

	"github.com/braedonsaunders/ether/internal/modlog"
)

type modlogKey struct{}

func modlogMethod(method string) bool {
	switch method {
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		return true
	}
	return false
}

// recordConsoleChange stores one owner change in the audit log. Bodies are
// never read; only the route, its path values and the result are kept.
func (h *Handler) recordConsoleChange(r *http.Request, status int) {
	if status == 0 {
		status = http.StatusOK
	}
	access, _ := RequestAccess(r.Context())
	entry, ok := modlog.ConsoleEntry(modlog.ConsoleRequest{
		Method:    r.Method,
		Pattern:   r.Pattern,
		Path:      r.URL.Path,
		PathValue: r.PathValue,
		Status:    status,
		OwnerID:   access.OwnerID,
	})
	if !ok {
		return
	}
	if access.Staff {
		entry.Actor = access.StaffName
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 5*time.Second)
	defer cancel()
	if err := h.deps.ModLog.Add(ctx, entry); err != nil {
		h.log.WarnContext(ctx, "modlog: store console change", "err", err)
	}
}

// handleModLog serves GET /api/modlog?q=&category=&before=&limit=.
func (h *Handler) handleModLog(w http.ResponseWriter, r *http.Request) {
	if h.deps.ModLog == nil {
		writeJSON(w, http.StatusOK, modlog.Page{Entries: []modlog.Entry{}, Categories: []modlog.CategoryCount{}})
		return
	}
	q := r.URL.Query()
	before, _ := strconv.ParseInt(q.Get("before"), 10, 64)
	limit, _ := strconv.Atoi(q.Get("limit"))
	page, err := h.deps.ModLog.List(r.Context(), modlog.Query{
		Q:        q.Get("q"),
		Category: q.Get("category"),
		Before:   before,
		Limit:    limit,
	})
	if err != nil {
		h.log.WarnContext(r.Context(), "modlog: list", "err", err)
		writeError(w, http.StatusInternalServerError, "modlog_unavailable", "The audit log couldn't be read.")
		return
	}
	writeJSON(w, http.StatusOK, page)
}

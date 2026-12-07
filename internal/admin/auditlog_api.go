package admin

import (
	"net/http"
	"strconv"

	"github.com/braedonsaunders/ether/internal/auditlog"
)

type auditlogKey struct{}

func auditlogMethod(method string) bool {
	switch method {
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		return true
	}
	return false
}

// recordConsoleChange stores one owner change in the audit log. Bodies are
// never read. Only the registered pattern and result are kept.
func (h *Handler) recordConsoleChange(r *http.Request, status int) {
	if status == 0 {
		status = http.StatusOK
	}
	access, _ := RequestAccess(r.Context())
	entry, ok := auditlog.ConsoleEntry(auditlog.ConsoleRequest{
		Method:  r.Method,
		Pattern: r.Pattern,
		Path:    r.URL.Path,
		Status:  status,
		ActorID: access.OwnerID,
	})
	if !ok {
		return
	}
	if access.Admins {
		entry.Actor = access.AdminsName
		entry.ActorID = access.AdministratorID
	}
	h.deps.AuditLog.Record(entry)
}

// handleAuditLog serves GET /api/audit-log?q=&category=&before=&limit=.
func (h *Handler) handleAuditLog(w http.ResponseWriter, r *http.Request) {
	if h.deps.AuditLog == nil {
		writeJSON(w, http.StatusOK, auditlog.Page{Entries: []auditlog.Entry{}, Categories: []auditlog.CategoryCount{}})
		return
	}
	q := r.URL.Query()
	before, _ := strconv.ParseInt(q.Get("before"), 10, 64)
	limit, _ := strconv.Atoi(q.Get("limit"))
	page, err := h.deps.AuditLog.List(r.Context(), auditlog.Query{
		Q:        q.Get("q"),
		Category: q.Get("category"),
		Before:   before,
		Limit:    limit,
	})
	if err != nil {
		h.log.WarnContext(r.Context(), "auditlog: list", "err", err)
		writeError(w, http.StatusInternalServerError, "auditlog_unavailable", "The audit log couldn't be read.")
		return
	}
	writeJSON(w, http.StatusOK, page)
}

package admin

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/braedonsaunders/ether/internal/staff"
)

// staffSurface is the grant surface for staff console sign-ins. It is not
// the owner surface, so a staff grant never resolves as the owner.
const staffSurface = "staff-console"

type staffMember struct {
	id   int64
	name string
	role staff.Role
}

// staffAccess resolves a staff console token to its member and role.
func (h *Handler) staffAccess(r *http.Request, token string) (staffMember, bool) {
	if h.deps.Staff == nil || h.deps.IdentityGrants == nil || token == "" {
		return staffMember{}, false
	}
	viewer, err := h.deps.IdentityGrants.Resolve(r.Context(), staffSurface, token)
	if err != nil || viewer == nil || viewer.IsOwner {
		return staffMember{}, false
	}
	role, err := h.deps.Staff.RoleOf(r.Context(), viewer.ID)
	if err != nil {
		return staffMember{}, false
	}
	name := strings.TrimSpace(viewer.Title)
	if name == "" {
		name = viewer.Username
	}
	return staffMember{id: viewer.ID, name: name, role: role}, true
}

func (h *Handler) isStaffMember(ctx context.Context, viewerID int64) bool {
	if h.deps.Staff == nil {
		return false
	}
	_, err := h.deps.Staff.RoleOf(ctx, viewerID)
	return err == nil
}

// staffManager reports who is managing staff: the owner, or a member whose
// role holds staff.manage (the route gate already checked that).
func staffManager(r *http.Request) (access Access, owner bool) {
	access, _ = RequestAccess(r.Context())
	return access, access.Owner && !access.Staff
}

type staffMemberView struct {
	UserID  int64  `json:"userId"`
	RoleID  int64  `json:"roleId"`
	Name    string `json:"name"`
	AddedAt string `json:"addedAt"`
}

// handleStaff serves the roles, the members and the permission catalogue.
func (h *Handler) handleStaff(w http.ResponseWriter, r *http.Request) {
	if h.deps.Staff == nil {
		writeError(w, http.StatusNotFound, "not_found", "Administrator roles are unavailable.")
		return
	}
	roles, err := h.deps.Staff.Roles(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "staff_unavailable", "Administrator roles couldn't be read.")
		return
	}
	members, err := h.deps.Staff.Members(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "staff_unavailable", "Administrator roles couldn't be read.")
		return
	}
	views := make([]staffMemberView, 0, len(members))
	for _, m := range members {
		views = append(views, staffMemberView{UserID: m.UserID, RoleID: m.RoleID, Name: h.viewerName(r.Context(), m.UserID), AddedAt: m.AddedAt.Format("2006-01-02T15:04:05Z07:00")})
	}
	access, owner := staffManager(r)
	self := map[string]any{"owner": owner}
	if access.Staff {
		self["userId"] = access.OwnerID
		self["role"] = access.StaffRole
	}
	writeJSON(w, http.StatusOK, map[string]any{"roles": roles, "members": views, "catalog": staff.Catalog, "self": self})
}

func (h *Handler) viewerName(ctx context.Context, id int64) string {
	if h.deps.ActiveViewer == nil {
		return ""
	}
	u, err := h.deps.ActiveViewer(ctx, id)
	if err != nil || u == nil {
		return ""
	}
	if t := strings.TrimSpace(u.Title); t != "" {
		return t
	}
	return u.Username
}

func (h *Handler) handleStaffRoleSave(w http.ResponseWriter, r *http.Request) {
	if h.deps.Staff == nil {
		writeError(w, http.StatusNotFound, "not_found", "Administrator roles are unavailable.")
		return
	}
	var body staff.Role
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid", "invalid request")
		return
	}
	body.ID = 0
	access, owner := staffManager(r)
	if raw := r.PathValue("id"); raw != "" {
		id, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || id <= 0 {
			writeError(w, http.StatusBadRequest, "invalid", "invalid role")
			return
		}
		current, err := h.deps.Staff.Role(r.Context(), id)
		if err != nil {
			writeStaffError(w, err)
			return
		}
		// Editing a role is granting it again: the old and the new set must
		// both be within what the manager may hand out, and nobody edits
		// their own role.
		if !staff.CanGrant(access.StaffRole, owner, current) || (access.Staff && access.StaffRole.ID == id) {
			writeStaffError(w, staff.ErrNotAllowed)
			return
		}
		body.ID = id
	}
	if !staff.CanGrant(access.StaffRole, owner, body) {
		writeStaffError(w, staff.ErrNotAllowed)
		return
	}
	role, err := h.deps.Staff.SaveRole(r.Context(), body)
	if err != nil {
		writeStaffError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, role)
}

func (h *Handler) handleStaffRoleDelete(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if h.deps.Staff == nil || err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "invalid", "invalid role")
		return
	}
	access, owner := staffManager(r)
	current, err := h.deps.Staff.Role(r.Context(), id)
	if err != nil {
		writeStaffError(w, err)
		return
	}
	if !staff.CanGrant(access.StaffRole, owner, current) || (access.Staff && access.StaffRole.ID == id) {
		writeStaffError(w, staff.ErrNotAllowed)
		return
	}
	if err := h.deps.Staff.DeleteRole(r.Context(), id); err != nil {
		writeStaffError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (h *Handler) handleStaffMemberSet(w http.ResponseWriter, r *http.Request) {
	userID, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if h.deps.Staff == nil || err != nil || userID <= 0 {
		writeError(w, http.StatusBadRequest, "invalid", "invalid viewer")
		return
	}
	var body struct {
		RoleID int64 `json:"roleId"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid", "invalid request")
		return
	}
	access, owner := staffManager(r)
	if access.Staff && access.OwnerID == userID {
		writeStaffError(w, staff.ErrNotAllowed)
		return
	}
	if h.deps.ActiveViewer == nil {
		writeError(w, http.StatusServiceUnavailable, "unavailable", "Viewers are unavailable.")
		return
	}
	viewer, err := h.deps.ActiveViewer(r.Context(), userID)
	if err != nil || viewer == nil {
		writeStaffError(w, staff.ErrNotFound)
		return
	}
	if viewer.IsOwner {
		writeError(w, http.StatusBadRequest, "owner", "The owner already has every permission.")
		return
	}
	role, err := h.deps.Staff.Role(r.Context(), body.RoleID)
	if err != nil {
		writeStaffError(w, err)
		return
	}
	if !staff.CanGrant(access.StaffRole, owner, role) {
		writeStaffError(w, staff.ErrNotAllowed)
		return
	}
	// Moving someone off a role they hold is also a grant decision.
	if current, err := h.deps.Staff.RoleOf(r.Context(), userID); err == nil && !staff.CanGrant(access.StaffRole, owner, current) {
		writeStaffError(w, staff.ErrNotAllowed)
		return
	}
	if err := h.deps.Staff.SetMember(r.Context(), userID, role.ID); err != nil {
		writeStaffError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (h *Handler) handleStaffMemberRemove(w http.ResponseWriter, r *http.Request) {
	userID, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if h.deps.Staff == nil || err != nil || userID <= 0 {
		writeError(w, http.StatusBadRequest, "invalid", "invalid viewer")
		return
	}
	access, owner := staffManager(r)
	if access.Staff && access.OwnerID == userID {
		writeStaffError(w, staff.ErrNotAllowed)
		return
	}
	current, err := h.deps.Staff.RoleOf(r.Context(), userID)
	if err != nil {
		writeStaffError(w, err)
		return
	}
	if !staff.CanGrant(access.StaffRole, owner, current) {
		writeStaffError(w, staff.ErrNotAllowed)
		return
	}
	if err := h.deps.Staff.RemoveMember(r.Context(), userID); err != nil {
		writeStaffError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func writeStaffError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, staff.ErrNotFound):
		writeError(w, http.StatusNotFound, "not_found", "That role or member doesn't exist.")
	case errors.Is(err, staff.ErrInvalid):
		writeError(w, http.StatusBadRequest, "invalid", "A role needs a name of up to 40 characters and a #rrggbb colour.")
	case errors.Is(err, staff.ErrNotAllowed):
		writeError(w, http.StatusForbidden, "staff_forbidden", "You can't give out more than your own role allows.")
	default:
		writeError(w, http.StatusInternalServerError, "staff_unavailable", "Administrator roles couldn't be saved.")
	}
}

// Package staff lets the owner share the console. A role is a named set of
// permissions; each staff member holds one role. A co-owner role holds every
// permission, including ones added later, but never the owner's own account
// and sign-in routes. The owner stays the only owner.
package staff

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/braedonsaunders/ether/internal/store"
)

func init() {
	store.Register("staff", 1, `
CREATE TABLE staff_roles (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	name TEXT NOT NULL,
	color TEXT NOT NULL DEFAULT '',
	co_owner INTEGER NOT NULL DEFAULT 0,
	permissions TEXT NOT NULL DEFAULT '[]',
	created_at INTEGER NOT NULL
);
CREATE TABLE staff_members (
	user_id INTEGER PRIMARY KEY,
	role_id INTEGER NOT NULL,
	added_at INTEGER NOT NULL
);
CREATE INDEX staff_members_role ON staff_members(role_id);
`)
	// A removed viewer leaves staff with them. A merge never carries a staff
	// seat to another account; the owner gives it again if they mean to.
	store.RegisterViewerTable("staff", "staff_members", "user_id", store.ViewerMergeDrop)
}

// Errors safe to show the console.
var (
	ErrNotFound   = errors.New("staff: not found")
	ErrInvalid    = errors.New("staff: invalid role")
	ErrNotAllowed = errors.New("staff: not allowed")
)

// MaxRoles bounds how many roles a server keeps.
const MaxRoles = 50

// Role is a named set of permissions.
type Role struct {
	ID          int64    `json:"id"`
	Name        string   `json:"name"`
	Color       string   `json:"color,omitempty"`
	CoOwner     bool     `json:"coOwner,omitempty"`
	Permissions []string `json:"permissions"`
	Members     int      `json:"members"`
}

// Member is one staff account.
type Member struct {
	UserID  int64     `json:"userId"`
	RoleID  int64     `json:"roleId"`
	AddedAt time.Time `json:"addedAt"`
}

// Store reads and writes roles and members.
type Store struct {
	db  *sql.DB
	now func() time.Time
}

// NewStore returns a Store on db.
func NewStore(db *sql.DB) *Store { return &Store{db: db, now: time.Now} }

var colorRe = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)

// Normalize trims r and checks it. Unknown permissions are dropped; a
// co-owner role stores no list because it holds everything.
func Normalize(r Role) (Role, error) {
	r.Name = strings.TrimSpace(r.Name)
	if r.Name == "" || utf8.RuneCountInString(r.Name) > 40 {
		return r, ErrInvalid
	}
	r.Color = strings.TrimSpace(r.Color)
	if r.Color != "" && !colorRe.MatchString(r.Color) {
		return r, ErrInvalid
	}
	if r.CoOwner {
		r.Permissions = []string{}
		return r, nil
	}
	seen := map[string]bool{}
	perms := []string{}
	for _, p := range r.Permissions {
		if Known(p) && !seen[p] {
			seen[p] = true
			perms = append(perms, p)
		}
	}
	slices.Sort(perms)
	r.Permissions = perms
	return r, nil
}

// Roles lists every role with its member count.
func (s *Store) Roles(ctx context.Context) ([]Role, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT r.id, r.name, r.color, r.co_owner, r.permissions,
		(SELECT COUNT(*) FROM staff_members m WHERE m.role_id = r.id)
		FROM staff_roles r ORDER BY r.co_owner DESC, r.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Role{}
	for rows.Next() {
		r, err := scanRole(rows.Scan)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// Role returns one role.
func (s *Store) Role(ctx context.Context, id int64) (Role, error) {
	r, err := scanRole(s.db.QueryRowContext(ctx, `SELECT r.id, r.name, r.color, r.co_owner, r.permissions,
		(SELECT COUNT(*) FROM staff_members m WHERE m.role_id = r.id)
		FROM staff_roles r WHERE r.id = ?`, id).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return Role{}, ErrNotFound
	}
	return r, err
}

func scanRole(scan func(...any) error) (Role, error) {
	var r Role
	var co int
	var perms string
	if err := scan(&r.ID, &r.Name, &r.Color, &co, &perms, &r.Members); err != nil {
		return r, err
	}
	r.CoOwner = co != 0
	r.Permissions = []string{}
	_ = json.Unmarshal([]byte(perms), &r.Permissions)
	return r, nil
}

// SaveRole creates r (ID 0) or replaces it.
func (s *Store) SaveRole(ctx context.Context, r Role) (Role, error) {
	r, err := Normalize(r)
	if err != nil {
		return r, err
	}
	perms, _ := json.Marshal(r.Permissions)
	co := 0
	if r.CoOwner {
		co = 1
	}
	if r.ID == 0 {
		var n int
		if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM staff_roles`).Scan(&n); err != nil {
			return r, err
		}
		if n >= MaxRoles {
			return r, ErrInvalid
		}
		res, err := s.db.ExecContext(ctx, `INSERT INTO staff_roles(name, color, co_owner, permissions, created_at) VALUES(?, ?, ?, ?, ?)`,
			r.Name, r.Color, co, string(perms), s.now().Unix())
		if err != nil {
			return r, err
		}
		if r.ID, err = res.LastInsertId(); err != nil {
			return r, err
		}
		return s.Role(ctx, r.ID)
	}
	res, err := s.db.ExecContext(ctx, `UPDATE staff_roles SET name=?, color=?, co_owner=?, permissions=? WHERE id=?`,
		r.Name, r.Color, co, string(perms), r.ID)
	if err != nil {
		return r, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return r, ErrNotFound
	}
	return s.Role(ctx, r.ID)
}

// DeleteRole removes a role and takes it from its members.
func (s *Store) DeleteRole(ctx context.Context, id int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `DELETE FROM staff_roles WHERE id=?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM staff_members WHERE role_id=?`, id); err != nil {
		return err
	}
	return tx.Commit()
}

// Members lists every staff member.
func (s *Store) Members(ctx context.Context) ([]Member, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT user_id, role_id, added_at FROM staff_members ORDER BY added_at, user_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Member{}
	for rows.Next() {
		var m Member
		var at int64
		if err := rows.Scan(&m.UserID, &m.RoleID, &at); err != nil {
			return nil, err
		}
		m.AddedAt = time.Unix(at, 0).UTC()
		out = append(out, m)
	}
	return out, rows.Err()
}

// SetMember gives userID the role roleID, adding them to staff if needed.
func (s *Store) SetMember(ctx context.Context, userID, roleID int64) error {
	if userID <= 0 {
		return ErrInvalid
	}
	if _, err := s.Role(ctx, roleID); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO staff_members(user_id, role_id, added_at) VALUES(?, ?, ?)
		ON CONFLICT(user_id) DO UPDATE SET role_id=excluded.role_id`, userID, roleID, s.now().Unix())
	return err
}

// RemoveMember takes userID off staff.
func (s *Store) RemoveMember(ctx context.Context, userID int64) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM staff_members WHERE user_id=?`, userID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// RoleOf returns userID's role, or ErrNotFound when they are not staff.
func (s *Store) RoleOf(ctx context.Context, userID int64) (Role, error) {
	if s == nil || s.db == nil || userID <= 0 {
		return Role{}, ErrNotFound
	}
	r, err := scanRole(s.db.QueryRowContext(ctx, `SELECT r.id, r.name, r.color, r.co_owner, r.permissions, 0
		FROM staff_members m JOIN staff_roles r ON r.id = m.role_id WHERE m.user_id = ?`, userID).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return Role{}, ErrNotFound
	}
	return r, err
}

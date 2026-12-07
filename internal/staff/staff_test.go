package staff

import (
	"context"
	"errors"
	"testing"

	"github.com/braedonsaunders/ether/internal/store"
)

func TestRoleAllows(t *testing.T) {
	mod := Role{Permissions: []string{"viewers.view", "activity.view", "activity.control", "logs.view"}}
	co := Role{CoOwner: true}
	cases := []struct {
		role         Role
		method, path string
		want         bool
	}{
		{mod, "GET", "/api/bootstrap", true},
		{mod, "GET", "/api/viewers", true},
		{mod, "DELETE", "/api/viewers/7", false},
		{mod, "POST", "/api/activity/sessions/abc/stop", true},
		{mod, "GET", "/api/config/server", false},
		{mod, "GET", "/api/modlog", true},
		{mod, "DELETE", "/api/logs", false},
		{mod, "GET", "/api/staff", false},
		{mod, "GET", "/api/unknown-area", false},
		{mod, "POST", "/api/viewers/preview", true},
		{co, "PUT", "/api/config/server", true},
		{co, "GET", "/api/unknown-area", true},
		{co, "DELETE", "/api/auth/lockouts", false},
		{co, "GET", "/api/me/identities", false},
		{co, "POST", "/api/setup/finish", false},
		{mod, "GET", "/ether/api/viewers", false},
	}
	for _, tc := range cases {
		if got := tc.role.Allows(tc.method, tc.path); got != tc.want {
			t.Errorf("co=%v %s %s = %v, want %v", tc.role.CoOwner, tc.method, tc.path, got, tc.want)
		}
	}
}

func TestCanGrant(t *testing.T) {
	mod := Role{Permissions: []string{"viewers.view", "viewers.manage", "staff.manage"}}
	if !CanGrant(mod, false, Role{Permissions: []string{"viewers.view"}}) {
		t.Fatal("a manager may hand out what they hold")
	}
	if CanGrant(mod, false, Role{Permissions: []string{"server.manage"}}) {
		t.Fatal("a manager may not hand out more than they hold")
	}
	if CanGrant(Role{CoOwner: true}, false, Role{CoOwner: true}) {
		t.Fatal("only the owner hands out co-owner")
	}
	if !CanGrant(Role{}, true, Role{CoOwner: true}) {
		t.Fatal("the owner may hand out anything")
	}
}

func TestNormalize(t *testing.T) {
	r, err := Normalize(Role{Name: "  Mods ", Color: "#AA00ff", Permissions: []string{"viewers.view", "nope", "viewers.view", "activity.view"}})
	if err != nil || r.Name != "Mods" || len(r.Permissions) != 2 || r.Permissions[0] != "activity.view" {
		t.Fatalf("normalize: %+v %v", r, err)
	}
	if _, err := Normalize(Role{Name: ""}); !errors.Is(err, ErrInvalid) {
		t.Fatal("a name is required")
	}
	if _, err := Normalize(Role{Name: "x", Color: "red"}); !errors.Is(err, ErrInvalid) {
		t.Fatal("colour must be #rrggbb")
	}
	if r, _ := Normalize(Role{Name: "Co", CoOwner: true, Permissions: []string{"viewers.view"}}); len(r.Permissions) != 0 {
		t.Fatal("a co-owner role stores no list")
	}
}

func TestStoreRolesAndMembers(t *testing.T) {
	ctx := context.Background()
	s := NewStore(store.OpenTest(t))
	mods, err := s.SaveRole(ctx, Role{Name: "Mods", Permissions: []string{"viewers.view"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetMember(ctx, 5, mods.ID); err != nil {
		t.Fatal(err)
	}
	role, err := s.RoleOf(ctx, 5)
	if err != nil || role.Name != "Mods" || !role.Has("viewers.view") || role.Has("viewers.manage") {
		t.Fatalf("role of member: %+v %v", role, err)
	}
	mods.Permissions = append(mods.Permissions, "viewers.manage")
	if _, err := s.SaveRole(ctx, mods); err != nil {
		t.Fatal(err)
	}
	if role, _ := s.RoleOf(ctx, 5); !role.Has("viewers.manage") {
		t.Fatal("role edits reach members at once")
	}
	roles, _ := s.Roles(ctx)
	if len(roles) != 1 || roles[0].Members != 1 {
		t.Fatalf("roles: %+v", roles)
	}
	if err := s.SetMember(ctx, 6, 999); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown role: %v", err)
	}
	if err := s.DeleteRole(ctx, mods.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RoleOf(ctx, 5); !errors.Is(err, ErrNotFound) {
		t.Fatal("deleting a role takes it from its members")
	}
	if err := s.RemoveMember(ctx, 5); !errors.Is(err, ErrNotFound) {
		t.Fatal("member already gone")
	}
}

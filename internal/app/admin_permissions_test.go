package app

import (
	"net/http"
	"strings"
	"testing"

	"github.com/braedonsaunders/ether/internal/admins"
)

func TestRegisteredConsolePermissions(t *testing.T) {
	a := setupTestApp(t, true)
	for _, route := range a.adminRoutes.Routes() {
		if !strings.HasPrefix(route.Pattern, "/api/") {
			continue
		}
		p := admins.Permission(route.Method, route.Pattern)
		if p != admins.OwnerOnly && p != admins.ConsoleRead && !admins.Known(p) {
			t.Errorf("classify %s %s", route.Method, route.Pattern)
		}
		if route.Method != http.MethodGet && route.Method != http.MethodHead && p == admins.ConsoleRead {
			t.Errorf("unrestricted write %s %s", route.Method, route.Pattern)
		}
	}
}

package admin

import (
	"net/http"

	"github.com/braedonsaunders/ether/internal/frontend/kit/route"
	"github.com/braedonsaunders/ether/internal/identity"
)

var ownerAPIReadRoutes = map[route.Route]bool{
	{Method: "GET", Pattern: "/api/status"}:               true,
	{Method: "GET", Pattern: "/api/status/{name}"}:        true,
	{Method: "GET", Pattern: "/api/llm/health"}:           true,
	{Method: "GET", Pattern: "/api/local-folders/health"}: true,
}

var ownerAPIFullRoutes = map[route.Route]bool{
	{Method: "POST", Pattern: "/api/libraries/list"}:                  true,
	{Method: "POST", Pattern: "/api/libraries/{id}/sync"}:             true,
	{Method: "POST", Pattern: "/api/local-folders/roots/{id}/rescan"}: true,
	{Method: "POST", Pattern: "/api/catalog/title/{key}/refresh"}:     true,
}

func allowOwnerAPIRoute(w http.ResponseWriter, r *http.Request, rt route.Route) bool {
	access, _ := RequestAccess(r.Context())
	allowed := ownerAPIReadRoutes[rt] || access.OwnerAPIScope == identity.ScopeFull && ownerAPIFullRoutes[rt]
	if allowed && rt.Pattern == "/api/status/{name}" {
		switch r.PathValue("name") {
		case "artwork", "cache", "catalog", "catalog-jobs", "clients", "database", "prefetch", "providers", "storage", "stream", "updates", "upload-budget", "widget":
		default:
			allowed = false
		}
	}
	if !allowed {
		ownerAPIForbidden(w)
	}
	return allowed
}

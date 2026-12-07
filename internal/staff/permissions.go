package staff

import (
	"net/http"
	"strings"
)

// Group is one block of the permission editor. View lets a member open the
// area; Manage lets them change it.
type Group struct {
	Key         string   `json:"key"`
	Permissions []string `json:"permissions"`
	// Segments are the /api/<segment> areas the group covers.
	Segments []string `json:"-"`
	// Console routes the group opens, for the sidebar.
	Routes []string `json:"routes"`
}

// Catalog is every permission, grouped as the console shows them. Areas not
// listed here are open only to the owner and co-owners.
var Catalog = []Group{
	{Key: "activity", Permissions: []string{"activity.view", "activity.control"},
		Segments: []string{"activity", "stats", "experience", "quality", "insights", "timeline", "devices"},
		Routes:   []string{"/activity"}},
	{Key: "viewers", Permissions: []string{"viewers.view", "viewers.manage"},
		Segments: []string{"viewers", "users", "invite", "quickconnect", "safety", "viewer-plex-defaults", "access", "groups", "newsletter"},
		Routes:   []string{"/viewers"}},
	{Key: "library", Permissions: []string{"library.view", "library.manage"},
		Segments: []string{"libraries", "library", "catalog", "metadata", "collections", "pages", "posters", "poster-folders", "row-sources",
			"discovery", "recommendations", "calendar", "onair", "markers", "availability", "views", "provider-import", "image",
			"subtitle-sync", "adoption", "overlays"},
		Routes: []string{"/libraries", "/collections", "/metadata", "/recommendations", "/calendar"}},
	{Key: "sources", Permissions: []string{"sources.view", "sources.manage"},
		Segments: []string{"sources", "releases", "indexer", "indexer-order", "indexer-sites", "indexer-usage", "cache", "debrid",
			"stream-preferences", "mdblist", "simkl", "arr-integrations", "pins", "blocklist", "quality-import"},
		Routes: []string{"/sources", "/releases", "/cache"}},
	{Key: "livetv", Permissions: []string{"livetv.view", "livetv.manage"},
		Segments: []string{"livetv", "guide", "channels", "programme"},
		Routes:   []string{"/livetv"}},
	{Key: "apps", Permissions: []string{"apps.view", "apps.manage"},
		Segments: []string{"frontends", "apps", "vela", "plex-servers", "plex", "services", "remote-access", "playback"},
		Routes:   []string{"/apps", "/services", "/playback"}},
	{Key: "plugins", Permissions: []string{"plugins.view", "plugins.manage"},
		Segments: []string{"plugins", "plugins-setup", "plugin-tests", "extend", "flows", "agent", "mcp", "llm", "proposals", "actions"},
		Routes:   []string{"/plugins", "/flows"}},
	{Key: "server", Permissions: []string{"server.view", "server.manage"},
		Segments: []string{"config", "server", "notifications", "outbound", "maintenance", "updates", "backups", "restore", "cluster",
			"system", "hardware", "migration", "test", "disk", "health"},
		Routes: []string{"/server", "/notifications", "/maintenance", "/cluster"}},
	{Key: "logs", Permissions: []string{"logs.view"},
		Segments: []string{"logs", "modlog", "support", "traces"},
		Routes:   []string{"/maintenance/logs", "/maintenance/modlog"}},
	{Key: "staff", Permissions: []string{"staff.manage"},
		Segments: []string{"staff"},
		Routes:   []string{"/viewers/staff"}},
}

// everyone are areas any staff member needs to load the console at all.
var everyone = map[string]bool{"bootstrap": true, "dashboard": true, "status": true, "startup-status": true, "stream": true}

// ownerOnly are the owner's own account and sign-in, closed even to
// co-owners so nobody but the owner can take the server.
var ownerOnly = map[string]bool{"auth": true, "me": true, "setup": true, "identities": true, "password": true, "owner": true}

// readLike POST endpoints only read or try something.
var readLike = map[string]bool{
	"preview": true, "search": true, "check": true, "simulate": true, "poll": true, "list": true, "lookup": true,
	"test": true, "validate": true, "query": true, "resolve": true, "suggest": true, "explain": true, "probe": true,
	"estimate": true, "count": true,
}

var known = func() map[string]bool {
	m := map[string]bool{}
	for _, g := range Catalog {
		for _, p := range g.Permissions {
			m[p] = true
		}
	}
	return m
}()

// Known reports whether p is a permission.
func Known(p string) bool { return known[p] }

// Has reports whether r holds permission p.
func (r Role) Has(p string) bool {
	if r.CoOwner {
		return true
	}
	for _, have := range r.Permissions {
		if have == p {
			return true
		}
	}
	return false
}

// Allows reports whether r may make this console API request. path starts
// with /api/.
func (r Role) Allows(method, path string) bool {
	rest, ok := strings.CutPrefix(path, "/api/")
	if !ok {
		return false
	}
	segs := strings.Split(strings.Trim(rest, "/"), "/")
	first := segs[0]
	if ownerOnly[first] {
		return false
	}
	if everyone[first] {
		return true
	}
	if r.CoOwner {
		return true
	}
	group, ok := groupFor(first)
	if !ok {
		return false
	}
	write := !(method == http.MethodGet || method == http.MethodHead || method == http.MethodOptions)
	if write && method == http.MethodPost && readLike[segs[len(segs)-1]] {
		write = false
	}
	if !write {
		for _, p := range group.Permissions {
			if r.Has(p) {
				return true
			}
		}
		return false
	}
	// Clearing server logs takes server management, so a log reader cannot
	// wipe them.
	if group.Key == "logs" {
		return r.Has("server.manage")
	}
	// The group's last permission is the one that changes things.
	return r.Has(group.Permissions[len(group.Permissions)-1])
}

func groupFor(segment string) (Group, bool) {
	for _, g := range Catalog {
		for _, s := range g.Segments {
			if s == segment {
				return g, true
			}
		}
	}
	return Group{}, false
}

// CanGrant reports whether a member holding by may hand out role r: never a
// co-owner role, and only permissions they hold themselves. The owner may
// grant anything; pass ownerAll for them.
func CanGrant(by Role, ownerAll bool, r Role) bool {
	if ownerAll {
		return true
	}
	if r.CoOwner {
		return false
	}
	if by.CoOwner {
		return true
	}
	for _, p := range r.Permissions {
		if !by.Has(p) {
			return false
		}
	}
	return true
}

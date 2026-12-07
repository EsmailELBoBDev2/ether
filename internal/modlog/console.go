package modlog

import (
	"net/http"
	"strings"
	"unicode"
)

// ConsoleRequest is what the console recorder knows about one owner request.
// It never carries the body.
type ConsoleRequest struct {
	Method string
	// Pattern is the matched route ("PUT /api/config/{key}" or the subtree
	// "/api/plugins/").
	Pattern string
	// Path is the request path, starting at /api/.
	Path string
	// PathValue returns a route wildcard's value. Nil means none.
	PathValue func(string) string
	Status    int
	OwnerID   int64
}

// readLike are the last path segments of POST routes that only read or try
// something; they change nothing, so they stay out of the log.
var readLike = map[string]bool{
	"preview": true, "search": true, "check": true, "simulate": true, "poll": true,
	"list": true, "lookup": true, "test": true, "validate": true, "query": true,
	"resolve": true, "suggest": true, "explain": true, "stream": true, "probe": true,
	"estimate": true, "count": true, "heartbeat": true, "ping": true,
}

// skipPrefixes are console areas that are sign-in plumbing or the log itself.
var skipPrefixes = []string{"/api/auth/", "/api/me/", "/api/modlog", "/api/session"}

// ConsoleEntry turns an owner request into a log entry. It reports false for
// reads, failed requests and plumbing.
func ConsoleEntry(req ConsoleRequest) (Entry, bool) {
	switch req.Method {
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
	default:
		return Entry{}, false
	}
	if req.Status >= 400 || !strings.HasPrefix(req.Path, "/api/") {
		return Entry{}, false
	}
	for _, prefix := range skipPrefixes {
		if strings.HasPrefix(req.Path, prefix) || req.Path == strings.TrimSuffix(prefix, "/") {
			return Entry{}, false
		}
	}
	route := req.Pattern
	if _, rest, ok := strings.Cut(route, " "); ok {
		route = rest
	}
	var resource, targets []string
	if strings.Contains(route, "{") || (route != "" && !strings.HasSuffix(route, "/")) {
		// An exact route: wildcards are the targets.
		for _, seg := range splitPath(route) {
			if name, ok := wildcard(seg); ok {
				if req.PathValue != nil {
					if v := strings.TrimSpace(req.PathValue(name)); v != "" {
						targets = append(targets, v)
					}
				}
				continue
			}
			resource = append(resource, seg)
		}
	} else {
		// A subtree (plugins, collections, ...): guess which segments are ids.
		for _, seg := range splitPath(req.Path) {
			if looksLikeID(seg) {
				targets = append(targets, seg)
				continue
			}
			resource = append(resource, seg)
		}
	}
	if len(resource) > 0 && req.Method == http.MethodPost && readLike[resource[len(resource)-1]] {
		return Entry{}, false
	}
	label := humanize(resource)
	if label == "" {
		return Entry{}, false
	}
	actor := "owner"
	return Entry{
		Category: CategoryConsole,
		Action:   req.Method + " " + strings.Join(resource, "/"),
		Label:    label,
		Actor:    actor,
		ActorID:  req.OwnerID,
		Target:   strings.Join(targets, " › "),
		Status:   req.Status,
	}, true
}

func splitPath(p string) []string {
	p = strings.TrimPrefix(p, "/api/")
	var out []string
	for _, seg := range strings.Split(p, "/") {
		if seg != "" {
			out = append(out, seg)
		}
	}
	return out
}

func wildcard(seg string) (string, bool) {
	if !strings.HasPrefix(seg, "{") || !strings.HasSuffix(seg, "}") {
		return "", false
	}
	name := strings.TrimSuffix(strings.TrimPrefix(seg, "{"), "}")
	name = strings.TrimSuffix(name, "...")
	return name, name != "" && name != "$"
}

// looksLikeID reports path segments that name one thing rather than a kind
// of thing: numbers, dotted plugin ids, long hex or uuid-like tokens.
func looksLikeID(seg string) bool {
	if strings.Contains(seg, ".") || strings.Contains(seg, ":") || strings.Contains(seg, "%") {
		return true
	}
	digits, hex := 0, 0
	for _, r := range seg {
		switch {
		case unicode.IsDigit(r):
			digits++
			hex++
		case strings.ContainsRune("abcdefABCDEF", r):
			hex++
		case r == '-' || r == '_':
		default:
			return false
		}
	}
	if digits == len(seg) {
		return true
	}
	return len(seg) >= 16 && digits > 0 && hex >= len(seg)*3/4
}

func humanize(resource []string) string {
	parts := make([]string, 0, len(resource))
	for _, seg := range resource {
		seg = strings.NewReplacer("-", " ", "_", " ").Replace(seg)
		if seg != "" {
			parts = append(parts, seg)
		}
	}
	if len(parts) == 0 {
		return ""
	}
	parts[0] = upperFirst(parts[0])
	return strings.Join(parts, " › ")
}

func upperFirst(s string) string {
	for i, r := range s {
		return string(unicode.ToUpper(r)) + s[i+len(string(r)):]
	}
	return s
}

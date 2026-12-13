package clientlaunch

import (
	"fmt"
	"net/http"
	"strings"
)

func newRevisionTag() string { return fmt.Sprintf(`"%x"`, randomBytes()) }

func revisionMatch(condition, tag string, exists bool) bool {
	return exists && (condition == "*" || condition == tag)
}

// revisionPreconditions reports whether a checkpoint mutation can proceed.
func revisionPreconditions(header http.Header, tag string, exists bool) bool {
	return revisionStatus(header, tag, exists, false) == 0
}

func slotPrecondition(r *http.Request, tag string, exists bool) int {
	return revisionStatus(r.Header, tag, exists, r.Method == http.MethodGet || r.Method == http.MethodHead)
}

func revisionStatus(header http.Header, tag string, exists, read bool) int {
	match := strings.Join(header.Values("If-Match"), ",")
	if match != "" && !slotTagMatches(match, tag, exists, false) {
		return http.StatusPreconditionFailed
	}
	noneMatch := strings.Join(header.Values("If-None-Match"), ",")
	if slotTagMatches(noneMatch, tag, exists, true) {
		if read {
			return http.StatusNotModified
		}
		return http.StatusPreconditionFailed
	}
	return 0
}

func slotTagMatches(list, tag string, exists, allowWeak bool) bool {
	if !exists {
		return false
	}
	list = strings.TrimSpace(list)
	if list == "*" {
		return true
	}
	for list != "" {
		if rest, empty := strings.CutPrefix(list, ","); empty {
			list = strings.TrimSpace(rest)
			continue
		}
		value, weak := strings.CutPrefix(list, "W/")
		value, quoted := strings.CutPrefix(value, `"`)
		if !quoted {
			return false
		}
		// The comma separator can also appear inside the quoted tag.
		opaque, rest, closed := strings.Cut(value, `"`)
		rest = strings.TrimSpace(rest)
		if !closed || rest != "" && rest[0] != ',' {
			return false
		}
		if (!weak || allowWeak) && revisionMatch(`"`+opaque+`"`, tag, exists) {
			return true
		}
		list = rest
	}
	return false
}

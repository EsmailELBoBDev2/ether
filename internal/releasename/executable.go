// Package releasename recognizes filename suffixes in indexer titles and posted files.
package releasename

import (
	"regexp"
	"strings"
)

var (
	yencTail        = regexp.MustCompile(`(?i)\s*(?:-\s*)?yenc\b.*$`)
	trailingBracket = regexp.MustCompile(`\s*\[[^\]]{1,24}\]\s*$`)
	executableTail  = regexp.MustCompile(`(?i)\.(exe|scr|bat|cmd|com|msi|lnk|vbs|js|jar|apk|ps1|pif|hta)` +
		`(?:[ ._\t-]+` + volumeTag + `|\s*\((?:` + volumeTag + `|\d+/\d+)\)` +
		`|[ ._\t-]+(?:password(?:[ ._-]*protected|ed)?|pass|pwd)(?:\s*[:=]\s*\S+)?` +
		`|\s*(?:\{\{[^{}]+\}\}|\((?:password(?:ed)?|pass|pwd)\b[^()]*\)|\[(?:password(?:ed)?|pass|pwd)\b[^\[\]]*\]))*$`)
)

const volumeTag = `(?:par2?|vol(?:ume)?[ ._-]*\d+(?:[+-]\d+)?|part[ ._-]*\d+|\d{3,4})`

// IsExecutable reports whether a name ends in an executable or script
// extension, optionally followed by password, repair, or volume information.
// Keep the extension's dot: a word such as "Exe" in a title is not an extension.
func IsExecutable(name string) bool {
	return strings.Contains(name, ".") && executableTail.MatchString(strings.TrimRight(TrimFileDecorations(name), " ._-\t"))
}

// TrimFileDecorations removes common Usenet subject and release-name suffix tags.
func TrimFileDecorations(name string) string {
	name = strings.TrimSpace(name)
	name = strings.TrimSpace(yencTail.ReplaceAllString(name, ""))
	name = strings.Trim(name, `"'`)
	for trailingBracket.MatchString(name) {
		next := strings.TrimSpace(trailingBracket.ReplaceAllString(name, ""))
		if next == "" || next == name {
			break
		}
		name = strings.Trim(next, `"'`)
	}
	return strings.TrimSpace(name)
}

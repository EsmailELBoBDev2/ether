package livetv

import (
	"regexp"
	"strings"
)

const (
	eventDayText   = `(?:\p{Nd}{4}-\p{Nd}{2}-\p{Nd}{2}|\p{Nd}{1,2}/\p{Nd}{1,2}(?:/\p{Nd}{4})?|\p{Nd}{1,2}\s+[a-z]{3}(?:\s+\p{Nd}{4})?|today|tomorrow|mañana)`
	eventHourText  = `(?:\p{Nd}{1,2}[:.]\p{Nd}{2}(?:\s*(?:am|pm|ص|م))?|\p{Nd}{1,2}\s*(?:am|pm|ص|م))`
	eventClockText = eventHourText + `(?:\s*[-–]\s*` + eventHourText + `)?(?:\s*(?:utc|gmt|z|[+-]\d{2}:?\d{2}))?`
)

var (
	eventWhen      = regexp.MustCompile(`(?i)(?:\s+|[|•,]\s*)(?:ore\s+)?(?:((?:` + eventDayText + `))\s+)?(` + eventClockText + `)(?:\s+(` + eventDayText + `))?(?:\s+direkt)?$`)
	eventClockHint = regexp.MustCompile(`(?i)` + eventHourText)
)

func splitEventTime(body string) (title, date, clock string) {
	m := eventWhen.FindStringSubmatch(body)
	if m == nil {
		return body, "", ""
	}
	return strings.TrimRight(body[:len(body)-len(m[0])], " ,|•"), m[1] + m[3], m[2]
}

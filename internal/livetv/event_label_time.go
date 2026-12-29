package livetv

import (
	"regexp"
	"strings"
	"time"
)

const (
	eventDayText   = `(?:\p{Nd}{4}-\p{Nd}{2}-\p{Nd}{2}|\p{Nd}{1,2}/\p{Nd}{1,2}(?:/\p{Nd}{4})?|\p{Nd}{1,2}\s+[a-z]{3}(?:\s+\p{Nd}{4})?|today|tomorrow|mañana)`
	eventHourText  = `(?:\p{Nd}{1,2}[:.]\p{Nd}{2}(?:\s*(?:am|pm|ص|م))?|\p{Nd}{1,2}\s*(?:am|pm|ص|م))`
	eventClockText = eventHourText + `(?:\s*[-–]\s*` + eventHourText + `)?(?:\s*(?:utc|gmt|z|[+-]\d{2}:?\d{2}))?`
)

var (
	eventWhen       = regexp.MustCompile(`(?i)(?:\s+|[|•,]\s*)(?:ore\s+)?(?:((?:` + eventDayText + `))\s+)?(` + eventClockText + `)(?:\s+(` + eventDayText + `))?(?:\s+direkt)?$`)
	eventClockHint  = regexp.MustCompile(`(?i)` + eventHourText)
	eventClockParts = regexp.MustCompile(`(?i)^(` + eventHourText + `)(?:\s*[-–]\s*(` + eventHourText + `))?\s*(utc|gmt|z|[+-]\d{2}:?\d{2})?$`)
)

func splitEventTime(body string) (title, date, clock string) {
	m := eventWhen.FindStringSubmatch(body)
	if m == nil {
		return body, "", ""
	}
	return strings.TrimRight(body[:len(body)-len(m[0])], " ,|•"), m[1] + m[3], m[2]
}

func foldEventDigits(s string) string {
	return strings.Map(func(r rune) rune {
		for _, zero := range []rune{'٠', '۰', '０'} {
			if r >= zero && r <= zero+9 {
				return '0' + r - zero
			}
		}
		return r
	}, s)
}

func eventHour(raw string) (time.Time, error) {
	s := strings.ToUpper(strings.Join(strings.Fields(raw), ""))
	s = strings.NewReplacer(".", ":", "م", "PM", "ص", "AM").Replace(s)
	layout := "15:04"
	if strings.HasSuffix(s, "M") {
		layout = "3PM"
		if strings.Contains(s, ":") {
			layout = "3:04PM"
		}
	}
	return time.Parse(layout, s)
}

// Build a civil time and round-trip both offsets either side of a
// transition. Neither a skipped minute nor a repeated one is safe to bind.
func eventWallTime(day, hour time.Time, zone *time.Location) time.Time {
	y, m, d := day.Date()
	wall := time.Date(y, m, d, hour.Hour(), hour.Minute(), 0, 0, time.UTC)
	at := time.Date(y, m, d, hour.Hour(), hour.Minute(), 0, 0, zone)
	_, off := at.Zone()
	if !at.Add(time.Duration(off) * time.Second).Equal(wall) {
		return time.Time{}
	}
	before, after := at.ZoneBounds()
	for _, edge := range []time.Time{before.Add(-time.Second), after} {
		_, other := edge.In(zone).Zone()
		if other != off {
			_, actual := wall.Add(-time.Duration(other) * time.Second).In(zone).Zone()
			if actual == other {
				return time.Time{}
			}
		}
	}
	return at
}

func parseEventTime(date, clock string, now time.Time, zone *time.Location) (start, end time.Time) {
	parts := eventClockParts.FindStringSubmatch(foldEventDigits(clock))
	if parts == nil {
		return
	}
	if z := parts[3]; z != "" {
		zone = time.UTC
		if z[0] == '+' || z[0] == '-' {
			offset := strings.ReplaceAll(z, ":", "")
			if offset[1:3] > "14" || offset[3:] > "59" {
				return
			}
			parsed, err := time.ParseInLocation("-0700", offset, time.UTC)
			if err != nil {
				return
			}
			zone = parsed.Location()
		}
	}
	if zone == nil {
		return
	}
	hour, err := eventHour(parts[1])
	if err != nil {
		return
	}
	local := now.In(zone)
	day := local
	switch strings.ToLower(date) {
	case "", "today":
	case "tomorrow", "mañana":
		day = local.AddDate(0, 0, 1)
	default:
		s := foldEventDigits(date)
		for _, layout := range []string{"2006-01-02", "2/1/2006", "2 Jan 2006", "2/1", "2 Jan"} {
			day, err = time.Parse(layout, s)
			if err == nil {
				break
			}
		}
		if err != nil {
			return
		}
		if day.Year() == 0 {
			year := local.Year()
			if day.Month()-local.Month() > 6 {
				year--
			}
			if local.Month()-day.Month() > 6 {
				year++
			}
			candidate := time.Date(year, day.Month(), day.Day(), 0, 0, 0, 0, time.UTC)
			if candidate.Month() != day.Month() {
				return
			}
			day = candidate
		}
	}
	if date == "" {
		delta := (hour.Hour()-local.Hour())*60 + hour.Minute() - local.Minute()
		switch {
		case delta == 720 || delta == -720:
			return
		case delta > 720:
			day = day.AddDate(0, 0, -1)
		case delta < -720:
			day = day.AddDate(0, 0, 1)
		}
	}
	start = eventWallTime(day, hour, zone)
	if start.IsZero() || parts[2] == "" {
		return
	}
	finish, err := eventHour(parts[2])
	if err != nil || finish.Equal(hour) {
		return time.Time{}, time.Time{}
	}
	if finish.Before(hour) {
		day = day.AddDate(0, 0, 1)
	}
	end = eventWallTime(day, finish, zone)
	if !end.After(start) {
		return time.Time{}, time.Time{}
	}
	return
}

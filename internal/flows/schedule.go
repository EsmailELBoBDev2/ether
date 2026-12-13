package flows

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// ScheduleEntry represents one persisted trigger.schedule row in flows_schedules.
type ScheduleEntry struct {
	FlowID  string
	NodeID  string
	NextRun time.Time
	LastRun time.Time
}

// NextScheduleTime computes the next wall-clock UTC firing time strictly after
// after for cfg. Monotonic clock readings are stripped so sleep/resume or clock
// adjustments coalesce missed firings rather than creating a backlog storm.
func NextScheduleTime(cfg ScheduleTriggerConfig, after time.Time) (time.Time, error) {
	after = after.Round(0).UTC()

	hasCron := strings.TrimSpace(cfg.Cron) != ""
	hasEvery := strings.TrimSpace(cfg.Every) != ""
	if hasCron == hasEvery {
		return time.Time{}, fmt.Errorf("flows: schedule trigger requires exactly one of cron or every")
	}

	if hasEvery {
		d, err := ParseDuration(strings.TrimSpace(cfg.Every))
		if err != nil || d <= 0 {
			return time.Time{}, fmt.Errorf("flows: invalid schedule interval %q", cfg.Every)
		}
		return after.Add(d).UTC(), nil
	}

	loc := time.UTC
	if tz := strings.TrimSpace(cfg.Timezone); tz != "" {
		var err error
		loc, err = time.LoadLocation(tz)
		if err != nil {
			return time.Time{}, fmt.Errorf("flows: invalid schedule timezone %q: %w", cfg.Timezone, err)
		}
	}

	spec, err := parseCronSpec(cfg.Cron)
	if err != nil {
		return time.Time{}, err
	}
	return spec.Next(after.In(loc))
}

type cronSpec struct {
	minute  [60]bool
	hour    [24]bool
	dom     [32]bool // 1..31
	month   [13]bool // 1..12
	dow     [7]bool  // 0..6 (0 = Sunday)
	domWild bool
	dowWild bool
}

func parseCronSpec(expr string) (cronSpec, error) {
	expr = strings.TrimSpace(expr)
	switch expr {
	case "@hourly":
		expr = "0 * * * *"
	case "@daily", "@midnight":
		expr = "0 0 * * *"
	case "@weekly":
		expr = "0 0 * * 0"
	case "@monthly":
		expr = "0 0 1 * *"
	}
	fields := strings.Fields(expr)
	if len(fields) != 5 {
		return cronSpec{}, fmt.Errorf("flows: cron expression must have 5 fields (min hour dom month dow)")
	}

	var spec cronSpec
	spec.domWild = fields[2] == "*"
	spec.dowWild = fields[4] == "*"

	mins, err := parseCronField(fields[0], 0, 59)
	if err != nil {
		return cronSpec{}, fmt.Errorf("flows: cron minute: %w", err)
	}
	for _, v := range mins {
		spec.minute[v] = true
	}

	hours, err := parseCronField(fields[1], 0, 23)
	if err != nil {
		return cronSpec{}, fmt.Errorf("flows: cron hour: %w", err)
	}
	for _, v := range hours {
		spec.hour[v] = true
	}

	doms, err := parseCronField(fields[2], 1, 31)
	if err != nil {
		return cronSpec{}, fmt.Errorf("flows: cron day-of-month: %w", err)
	}
	for _, v := range doms {
		spec.dom[v] = true
	}

	months, err := parseCronField(fields[3], 1, 12)
	if err != nil {
		return cronSpec{}, fmt.Errorf("flows: cron month: %w", err)
	}
	for _, v := range months {
		spec.month[v] = true
	}

	dows, err := parseCronField(fields[4], 0, 7)
	if err != nil {
		return cronSpec{}, fmt.Errorf("flows: cron day-of-week: %w", err)
	}
	for _, v := range dows {
		if v == 7 {
			v = 0
		}
		spec.dow[v] = true
	}

	return spec, nil
}

func parseCronField(field string, minVal, maxVal int) ([]int, error) {
	var out []int
	for _, seg := range strings.Split(field, ",") {
		if seg == "" {
			return nil, fmt.Errorf("empty list segment")
		}
		base, stepStr, hasStep := strings.Cut(seg, "/")
		step := 1
		if hasStep {
			var err error
			step, err = strconv.Atoi(stepStr)
			if err != nil || step <= 0 || step > maxVal {
				return nil, fmt.Errorf("invalid step %q", stepStr)
			}
		}

		var lo, hi int
		switch {
		case base == "*":
			lo, hi = minVal, maxVal
		case strings.Contains(base, "-"):
			loStr, hiStr, _ := strings.Cut(base, "-")
			var err1, err2 error
			lo, err1 = strconv.Atoi(loStr)
			hi, err2 = strconv.Atoi(hiStr)
			if err1 != nil || err2 != nil || lo < minVal || hi > maxVal || lo > hi {
				return nil, fmt.Errorf("invalid range %q", base)
			}
		default:
			v, err := strconv.Atoi(base)
			if err != nil || v < minVal || v > maxVal {
				return nil, fmt.Errorf("value %q out of range [%d..%d]", base, minVal, maxVal)
			}
			lo = v
			if hasStep {
				hi = maxVal
			} else {
				hi = v
			}
		}

		for v := lo; v <= hi; v += step {
			out = append(out, v)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("field %q matches no values", field)
	}
	return out, nil
}

func (s cronSpec) matchesDay(t time.Time) bool {
	domMatch := s.dom[t.Day()]
	dowMatch := s.dow[int(t.Weekday())]
	if !s.domWild && !s.dowWild {
		return domMatch || dowMatch
	}
	return domMatch && dowMatch
}

var (
	errNoScheduleTime = errors.New("This schedule has no upcoming run. Choose a different day or time.")
	errScheduleSearch = errors.New("flows: schedule search exceeded iteration bound")
)

// Next finds the earliest UTC instant strictly after after in its location.
func (s cronSpec) Next(after time.Time) (time.Time, error) {
	loc := after.Location()
	// Allow the eight-year gap between leap days around a non-leap century.
	limit := after.AddDate(8, 0, 0)
	t := after

	for range 100000 {
		if t.After(limit) {
			return time.Time{}, errNoScheduleTime
		}
		// Represent civil time in UTC for calendar arithmetic. The offset is
		// valid only until the next transition, where we recheck all fields.
		_, offsetSeconds := t.Zone()
		offset := time.Duration(offsetSeconds) * time.Second
		wall := t.UTC().Add(offset)
		var boundary time.Time
		switch {
		case !s.month[int(wall.Month())]:
			boundary = time.Date(wall.Year(), wall.Month()+1, 1, 0, 0, 0, 0, time.UTC)
		case !s.matchesDay(wall):
			boundary = wall.Truncate(24 * time.Hour).Add(24 * time.Hour)
		case !s.hour[wall.Hour()]:
			boundary = wall.Truncate(time.Hour).Add(time.Hour)
		case !s.minute[wall.Minute()] || wall.Second() != 0 || wall.Nanosecond() != 0 || !t.After(after):
			boundary = wall.Truncate(time.Minute).Add(time.Minute)
		default:
			return t.UTC(), nil
		}
		next := boundary.Add(-offset)
		_, zoneEnd := t.ZoneBounds()
		if !zoneEnd.IsZero() && !zoneEnd.After(t) {
			// POSIX rules can report a synthetic year end early in a
			// leap year. Recheck at the next UTC day, as in core schedules.
			zoneEnd = t.UTC().Truncate(24 * time.Hour).Add(24 * time.Hour)
		}
		if !zoneEnd.IsZero() && zoneEnd.Before(next) {
			next = zoneEnd
		}
		t = next.In(loc)
	}
	return time.Time{}, errScheduleSearch
}

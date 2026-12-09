package core

import (
	"context"
	"time"
)

// Bedtime days name the day the sleep window starts (Sunday=0).
// An empty list means every day. Empty wakeTime defaults to 06:00;
// empty timezone uses the server's local timezone. WeekendTime, when set,
// is the bedtime on Friday and Saturday nights (before a weekend day);
// Time is every other night's.
type Bedtime struct {
	Time        string `json:"time"`
	WeekendTime string `json:"weekendTime,omitempty"`
	WakeTime    string `json:"wakeTime"`
	Timezone    string `json:"timezone"`
	Days        []int  `json:"days,omitempty"`
}

// WeekendNight reports whether a bedtime starting on day is a weekend
// night: Friday or Saturday, the nights before Saturday and Sunday.
func WeekendNight(day time.Weekday) bool {
	return day == time.Friday || day == time.Saturday
}

type BedtimeState struct {
	Active        bool       `json:"active"`
	NextAllowedAt *time.Time `json:"nextAllowedAt,omitempty"`
	StartsAt      *time.Time `json:"startsAt,omitempty"`
}

// Time limits an ErrBedtime can name. Bedtime and allowed hours have no name
// of their own, so every older reader keeps treating them as bedtime.
const (
	TimeLimitBedtime     = ""
	TimeLimitDailyWatch  = "daily_watch_time"
	TimeLimitItemsInARow = "episodes_in_a_row"
)

// ErrBedtime is an admission refusal by one of a viewer's time limits:
// bedtime, allowed hours, the daily watch time or episodes in a row. Every
// frontend shows Error() to the viewer. It never interrupts an item by
// itself; the limit enforcer stops running streams separately.
type ErrBedtime struct {
	NextAllowedAt time.Time
	// Limit names the time limit that refused; empty is bedtime.
	Limit string
	// Message, when set, replaces the default text (it carries the local
	// time and the viewer's numbers).
	Message string
}

func (e *ErrBedtime) Error() string {
	if e.Message != "" {
		return e.Message
	}
	switch e.Limit {
	case TimeLimitDailyWatch:
		return "Today's watch time is used up. Playback is allowed again at " + e.NextAllowedAt.Format(time.RFC3339) + "."
	case TimeLimitItemsInARow:
		return "That is enough episodes in a row for now. Playback is allowed again at " + e.NextAllowedAt.Format(time.RFC3339) + "."
	}
	return "It is bedtime. Playback is allowed again at " + e.NextAllowedAt.Format(time.RFC3339) + "."
}
func (e *ErrBedtime) Unwrap() error { return ErrUnauthorized }

// Code is the stable reason code events and clients see: "bedtime" or the
// limit's name.
func (e *ErrBedtime) Code() string {
	if e.Limit != "" {
		return e.Limit
	}
	return "bedtime"
}

type admissionItemKey struct{}

// WithAdmissionItem records the title a playback admission is for, so a
// limit that counts items (episodes in a row) can tell the next item from
// the one already playing.
func WithAdmissionItem(ctx context.Context, key RatingKey) context.Context {
	if key == 0 {
		return ctx
	}
	return context.WithValue(ctx, admissionItemKey{}, key)
}

// AdmissionItem is the title WithAdmissionItem recorded, or 0.
func AdmissionItem(ctx context.Context) RatingKey {
	if ctx == nil {
		return 0
	}
	key, _ := ctx.Value(admissionItemKey{}).(RatingKey)
	return key
}

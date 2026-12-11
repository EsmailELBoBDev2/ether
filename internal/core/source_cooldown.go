package core

import "time"

// SourceCooldownError carries a safe internal deadline and the account label.
type SourceCooldownError struct {
	Account string
	Until   time.Time
	Cause   error
}

func (e *SourceCooldownError) RetryAt() time.Time { return e.Until }
func (e *SourceCooldownError) Unwrap() error      { return e.Cause }
func (e *SourceCooldownError) Error() string {
	return e.Account + " asked Ether to slow down until " + e.Until.Local().Format("15:04")
}

// SourceRetryAt returns the earliest cooldown deadline in an error chain.
func SourceRetryAt(err error) time.Time {
	switch e := err.(type) {
	case interface{ RetryAt() time.Time }:
		return e.RetryAt()
	case interface{ Unwrap() error }:
		return SourceRetryAt(e.Unwrap())
	case interface{ Unwrap() []error }:
		var first time.Time
		for _, cause := range e.Unwrap() {
			if at := SourceRetryAt(cause); !at.IsZero() && (first.IsZero() || at.Before(first)) {
				first = at
			}
		}
		return first
	default:
		return time.Time{}
	}
}

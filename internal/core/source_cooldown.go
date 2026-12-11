package core

import "time"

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

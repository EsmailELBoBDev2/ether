// Package responseexpiry collects the earliest time a response can change
// without a data write. Readers can report boundaries through a request context.
package responseexpiry

import (
	"context"
	"strconv"
	"sync"
	"time"
)

type key struct{}

type Expiry struct {
	partition string
	mu        sync.Mutex
	until     time.Time
}

func Track(ctx context.Context, until time.Time, probed bool) (context.Context, *Expiry) {
	e := &Expiry{until: until}
	if probed {
		e.partition = "|release:" + strconv.FormatInt(until.Unix(), 10)
	}
	return context.WithValue(ctx, key{}, e), e
}

func From(ctx context.Context) *Expiry {
	e, _ := ctx.Value(key{}).(*Expiry)
	return e
}

func Note(ctx context.Context, at time.Time) {
	if e := From(ctx); e != nil {
		e.Limit(at)
	}
}

// Partition keeps an inner browse cache from reusing a result computed on
// the other side of the boundary that caused the wire cache to miss.
func Partition(ctx context.Context) string {
	if e := From(ctx); e != nil {
		return e.partition
	}
	return ""
}

func (e *Expiry) Limit(at time.Time) {
	if at.IsZero() {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.until.IsZero() || at.Before(e.until) {
		e.until = at
	}
}

func (e *Expiry) Until() time.Time {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.until
}

// Valid has no duration cap. Each response cache can apply its own TTL too.
func Valid(until, now time.Time) bool {
	return until.IsZero() || now.Before(until)
}

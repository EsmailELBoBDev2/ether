package clusterbus

import (
	"context"
	"sync"
	"sync/atomic"
	"time"
)

// Snapshot caches one immutable read result. The generation prevents an
// in-flight read from installing a value after a committed write.
type Snapshot[T any] struct {
	mu           sync.Mutex
	generation   atomic.Uint64
	value        T
	loaded       uint64
	expires      time.Time
	ready        bool
	invalidation *Invalidator
	ttl          time.Duration
}

// NewSnapshot follows committed writes on the cluster bus. A positive ttl
// bounds the impact of missed notifications during a rolling upgrade.
func NewSnapshot[T any](bus Bus, topic string, ttl time.Duration) *Snapshot[T] {
	s := &Snapshot[T]{ttl: ttl}
	s.invalidation = NewInvalidator(bus, topic, nil, func(context.Context, []string, bool) {
		s.Invalidate()
	})
	return s
}

func (s *Snapshot[T]) Close()      { s.invalidation.Close() }
func (s *Snapshot[T]) Invalidate() { s.generation.Add(1) }

func (s *Snapshot[T]) Changed() {
	s.Invalidate()
	s.invalidation.Notify("")
}

func (s *Snapshot[T]) Read(ctx context.Context, load func() (T, error)) (T, error) {
	if s == nil {
		return load()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		var zero T
		return zero, err
	}
	generation := s.generation.Load()
	now := time.Now()
	if s.ready && s.loaded == generation && (s.ttl == 0 || now.Before(s.expires)) {
		return s.value, nil
	}
	value, err := load()
	if err == nil && generation == s.generation.Load() {
		s.value, s.loaded, s.ready = value, generation, true
		s.expires = now.Add(s.ttl)
	}
	return value, err
}

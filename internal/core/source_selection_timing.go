package core

import "context"

type sourceSelectionTimingKey struct{}

// WithSourceSelectionTiming carries the current Play's timing observer
// through the resolver without coupling it to a frontend or timeline.
func WithSourceSelectionTiming(ctx context.Context, stage func(string) func()) context.Context {
	return context.WithValue(ctx, sourceSelectionTimingKey{}, stage)
}

func SourceSelectionStage(ctx context.Context, stage string) func() {
	if observe, ok := ctx.Value(sourceSelectionTimingKey{}).(func(string) func()); ok {
		return observe(stage)
	}
	return func() {}
}

package core

import "context"

type scopedEmbyLatestKey struct{}

// WithScopedEmbyLatest marks a Latest request made with a user path and library parent.
func WithScopedEmbyLatest(ctx context.Context) context.Context {
	return context.WithValue(ctx, scopedEmbyLatestKey{}, true)
}

func ScopedEmbyLatest(ctx context.Context) bool {
	enabled, _ := ctx.Value(scopedEmbyLatestKey{}).(bool)
	return enabled
}

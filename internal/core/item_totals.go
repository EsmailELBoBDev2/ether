package core

import "context"

type boundedItemTotalsKey struct{}

// WithBoundedItemTotals limits catalogue counts for client item listings.
// Internal callers that need exact totals use the ordinary context.
func WithBoundedItemTotals(ctx context.Context) context.Context {
	return context.WithValue(ctx, boundedItemTotalsKey{}, true)
}

func BoundedItemTotals(ctx context.Context) bool {
	bounded, _ := ctx.Value(boundedItemTotalsKey{}).(bool)
	return bounded
}

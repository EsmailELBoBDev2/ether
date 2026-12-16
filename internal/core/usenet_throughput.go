package core

import "context"

// UsenetThroughputRoute describes how a playback fetch may borrow capacity.
// The provider router still chooses a pool and admits the request normally.
type UsenetThroughputRoute struct {
	PreferBackup bool
	AllowBlock   bool
	UseBackup    func(primary, backup string)
}

type usenetThroughputRouteKey struct{}

func WithUsenetThroughputRoute(ctx context.Context, route UsenetThroughputRoute) context.Context {
	return context.WithValue(ctx, usenetThroughputRouteKey{}, route)
}

func UsenetThroughputRouteFrom(ctx context.Context) UsenetThroughputRoute {
	route, _ := ctx.Value(usenetThroughputRouteKey{}).(UsenetThroughputRoute)
	return route
}

// UsenetThroughputEvent is a change in backup usage for the current play.
type UsenetThroughputEvent struct {
	Recovered bool
	Delivered float64 // bytes per second
	Needed    float64 // bytes per second
}

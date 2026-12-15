package core

import (
	"context"
	"errors"
	"sync/atomic"
)

var ErrNetworkPreviewPending = errors.New("network preview could not finish within its budget")

type networkPreviewKey struct{}

// WithNetworkPreview lets a page preview report deferred network results
// even when a row source handles its own errors.
func WithNetworkPreview(ctx context.Context) (context.Context, func() bool) {
	if deferred, ok := ctx.Value(networkPreviewKey{}).(*atomic.Bool); ok {
		return ctx, deferred.Load
	}
	var deferred atomic.Bool
	return context.WithValue(ctx, networkPreviewKey{}, &deferred), deferred.Load
}

func IsNetworkPreview(ctx context.Context) bool {
	_, ok := ctx.Value(networkPreviewKey{}).(*atomic.Bool)
	return ok
}

func MarkNetworkPreviewPending(ctx context.Context) {
	if deferred, ok := ctx.Value(networkPreviewKey{}).(*atomic.Bool); ok {
		deferred.Store(true)
	}
}

// The top half of the ephemeral smart range is reserved for Networks.
const homeNetworkKeyStart = 850_000_000_000_000

func HomeNetworkKey(hash uint64) RatingKey {
	return SmartKey(homeNetworkKeyStart + int64(hash%uint64(EphemeralSmartEnd-homeNetworkKeyStart)))
}

func (k RatingKey) IsHomeNetwork() bool {
	return k.IsEphemeral() && k.payload() >= homeNetworkKeyStart
}

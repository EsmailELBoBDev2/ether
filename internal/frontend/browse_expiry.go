package frontend

import (
	"context"
	"time"

	"github.com/braedonsaunders/ether/internal/frontend/kit/responseexpiry"
)

// BrowseClock shares the catalogue clock with the wire cache. Hosts without
// a supplied clock use wall time.
func (h Host) BrowseClock() time.Time {
	if h.Now != nil {
		return h.Now()
	}
	return time.Now()
}

// TrackBrowseExpiry records the conservative deadline for a cache miss
// before reading the page. Readers can tighten it with scoped deadlines.
// A failed probe leaves the response usable but ineligible for caching.
func (h Host) TrackBrowseExpiry(ctx context.Context) (context.Context, *responseexpiry.Expiry, bool) {
	if h.BrowseBoundary == nil {
		ctx, expiry := responseexpiry.Track(ctx, time.Time{}, false)
		return ctx, expiry, true
	}
	now := h.BrowseClock()
	until, err := h.BrowseBoundary(ctx, now)
	if err != nil {
		ctx, expiry := responseexpiry.Track(ctx, now, false)
		return ctx, expiry, false
	}
	ctx, expiry := responseexpiry.Track(ctx, until, true)
	return ctx, expiry, true
}

package core

import "context"

// FullyCachedSource can prove that its opened file's complete byte range is
// currently retained on disk. Unknown coverage is reported as false.
type FullyCachedSource interface {
	FullyCached(context.Context) bool
}

// RetainedSegmentPeeker checks disk presence, size and a short payload prefix
// without fetching, updating cache recency or reconciling damaged entries.
type RetainedSegmentPeeker interface {
	PeekRetained(ctx context.Context, releaseID string, segment, prefixBytes int) ([]byte, int64, bool)
}

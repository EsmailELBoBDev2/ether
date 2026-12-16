package frontend

import (
	"context"
	"time"

	"github.com/braedonsaunders/ether/internal/transcode"
)

type PublishedRange = transcode.PublishedRange

// VelaPublishedOutput is an optional session port for retained HLS media.
// The caller holds its playback-plan lock. If target is set, the port
// calls accept synchronously only while the landing is still retained.
type VelaPublishedOutput interface {
	PublishedOutput(ctx context.Context, access SessionAccess, sessionID, mediaURL string, origin, duration time.Duration, target *time.Duration, accept func()) []PublishedRange
}

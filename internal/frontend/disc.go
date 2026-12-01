package frontend

import (
	"context"

	"github.com/braedonsaunders/ether/internal/disc"
)

// DiscSource binds authored playback to the release opened by the menu engine.
type DiscSource struct {
	disc.Binding
	Plan func(context.Context, disc.PlaybackTarget, PlayIntent) (PlayPlan, error)
}

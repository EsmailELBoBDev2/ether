package core

import (
	"context"
	"time"
)

type playbackRequestTimeKey struct{}

// WithPlaybackRequestTime records when the frontend received the play request.
func WithPlaybackRequestTime(ctx context.Context, at time.Time) context.Context {
	return context.WithValue(ctx, playbackRequestTimeKey{}, at)
}

func PlaybackRequestTime(ctx context.Context) time.Time {
	at, _ := ctx.Value(playbackRequestTimeKey{}).(time.Time)
	return at
}

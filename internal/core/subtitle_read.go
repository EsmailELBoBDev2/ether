package core

import "context"

type subtitleReadKey struct{}

// WithSubtitleRead marks playback subtitle extraction as background media I/O.
func WithSubtitleRead(ctx context.Context) context.Context {
	return context.WithValue(ctx, subtitleReadKey{}, true)
}

func IsSubtitleRead(ctx context.Context) bool {
	return ctx.Value(subtitleReadKey{}) == true
}

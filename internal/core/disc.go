package core

import (
	"context"
	"io"

	"github.com/braedonsaunders/ether/internal/disc"
)

// DiscMedia retains the exact analysed disc version while the menu runs.
type DiscMedia interface {
	disc.Source
	io.Closer
	Select(context.Context, disc.PlaybackTarget) (MediaSource, error)
}

type DiscMediaSource interface {
	OpenDisc(operation, lifetime context.Context) (DiscMedia, error)
}

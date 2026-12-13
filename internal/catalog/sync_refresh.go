package catalog

import (
	"errors"

	"github.com/braedonsaunders/ether/internal/tmdb"
)

type refreshOutcome uint8

const (
	refreshDeferred refreshOutcome = iota
	refreshProcessed
	refreshRemoved // provider returned 404, or the mirror no longer holds the row
)

// An ID stays deferred until its write commits or it is deliberately skipped.
// This also covers work the batch never started after cancellation.
type refreshResult map[int64]refreshOutcome

type refreshFailures struct {
	count int
}

func (f *refreshFailures) stop(err error) bool {
	f.count++
	return f.count >= 20 || errors.Is(err, tmdb.ErrUnavailable) || errors.Is(err, tmdb.ErrNoKey)
}

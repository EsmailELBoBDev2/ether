package core

import (
	"context"
	"sync/atomic"
)

// IndexerJoins counts the indexer requests a search took from a request
// another search already had running for the same indexer and query, in
// place of sending its own.
type IndexerJoins struct {
	n atomic.Int64
}

type indexerJoinsKey struct{}

// WithIndexerJoins returns ctx counting joined indexer requests. An inner
// search adds to its enclosing search's count.
func WithIndexerJoins(ctx context.Context) (context.Context, *IndexerJoins) {
	if j, ok := ctx.Value(indexerJoinsKey{}).(*IndexerJoins); ok && j != nil {
		return ctx, j
	}
	j := &IndexerJoins{}
	return context.WithValue(ctx, indexerJoinsKey{}, j), j
}

// NoteIndexerJoin records one joined indexer request on ctx's count, if any.
func NoteIndexerJoin(ctx context.Context) {
	if j, ok := ctx.Value(indexerJoinsKey{}).(*IndexerJoins); ok && j != nil {
		j.n.Add(1)
	}
}

// Count reports the joined requests. A nil count reports zero.
func (j *IndexerJoins) Count() int64 {
	if j == nil {
		return 0
	}
	return j.n.Load()
}

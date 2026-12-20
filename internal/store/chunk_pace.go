package store

import (
	"context"
	"sync"
	"time"
)

// Paced chunks.
//
// A chunk of online work holds the writer (SQLite) or its rows' locks
// (PostgreSQL) for as long as it takes, and every viewer write waits behind
// it. How many rows fit in a short hold depends on the disk, the machine and
// what each row costs, so a fixed number is either slow on a slow disk or
// needlessly small on a fast one. Each step of an online upgrade is paced
// instead: a chunk asks ChunkRows how many rows it may take, and the step
// sets the next answer from how long the last chunk held on.
//
// The answer starts small, grows by at most half again per chunk while
// chunks stay under chunkTarget, and falls in proportion as soon as one
// takes longer. It never exceeds the chunk's own ceiling, nor falls below
// chunkFloorRows. Outside an online upgrade (an offline Migrate, a new
// database) nothing waits behind the work, and ChunkRows is the ceiling.

const (
	// chunkTarget is how long one chunk should hold on.
	chunkTarget = 150 * time.Millisecond
	// chunkStartRows is where a step starts, below any ceiling that matters.
	chunkStartRows = 64
	// chunkFloorRows keeps a step moving on the slowest disk.
	chunkFloorRows = 8
)

type chunkPaceKey struct{}

// chunkPace paces the chunks of one step.
type chunkPace struct {
	mu   sync.Mutex
	rows int // the next chunk's row limit; 0 until the first chunk
	// asked is the limit the running chunk was given (the last ChunkRows).
	asked   int
	longest time.Duration
}

func withChunkPace(ctx context.Context, pace *chunkPace) context.Context {
	if pace == nil {
		return ctx
	}
	return context.WithValue(ctx, chunkPaceKey{}, pace)
}

// ChunkRows is how many rows the chunk running under ctx may read or write,
// at most ceiling.
func ChunkRows(ctx context.Context, ceiling int) int {
	pace, _ := ctx.Value(chunkPaceKey{}).(*chunkPace)
	if pace == nil || ceiling <= chunkFloorRows {
		return max(ceiling, 1)
	}
	pace.mu.Lock()
	defer pace.mu.Unlock()
	rows := pace.rows
	if rows == 0 {
		rows = chunkStartRows
	}
	rows = min(max(rows, chunkFloorRows), ceiling)
	pace.asked = max(pace.asked, rows)
	return rows
}

// observe sets the next chunk's limit from how long the last one held on.
func (p *chunkPace) observe(held time.Duration) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.longest = max(p.longest, held)
	asked := p.asked
	p.asked = 0
	if asked == 0 {
		// The chunk asked for no limit: it is bounded by its own ceiling.
		return
	}
	next := asked + asked/2
	if held > 0 {
		next = min(next, int(int64(asked)*int64(chunkTarget)/int64(held)))
	}
	p.rows = max(next, chunkFloorRows)
}

// held is the longest a chunk of the step has held on.
func (p *chunkPace) held() time.Duration {
	if p == nil {
		return 0
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.longest
}

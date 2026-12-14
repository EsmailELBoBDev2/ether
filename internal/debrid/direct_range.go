package debrid

import (
	"context"

	"github.com/braedonsaunders/ether/internal/core"
)

type directRangeKey struct{}

// A direct HTTP response owns one group of runs at a time. Keep their
// flights until consumed so a fast later run cannot evict its own bytes
// before the ordered response reaches them, even with disk caching off.
type directRange struct {
	end, groupEnd int64
	flights       map[int64]*blockFlight
}

func (s *httpSource) WithDirectRange(ctx context.Context, offset, length int64) context.Context {
	f := s.f
	if length < 8<<20 || offset < 0 || offset >= f.size || cap(f.conns) < 2 || f.isRateLimited() {
		return ctx
	}
	if p, _ := f.payload(); p.PluginStream {
		return ctx
	}
	end := offset + min(length, f.size-offset)
	return context.WithValue(ctx, directRangeKey{}, &directRange{
		end: (end-1)/f.e.block + 1,
	})
}

func (r *directRange) fill(f *remoteFile, ctx context.Context, first, maxRun int64) {
	if first < r.groupEnd || first >= r.end {
		return
	}
	_, conns, _ := f.e.tuning()
	lanes := int64(min(conns, cap(f.conns), defaultHostConnections))
	window := max(1, int64(maxReadAheadBytes)/f.e.block)
	group := min(r.end-first, window, lanes*min(maxRun, window))
	stride := (group + lanes - 1) / lanes
	r.groupEnd = first + group
	r.flights = make(map[int64]*blockFlight)
	for lo := first; lo < r.groupEnd; lo += stride {
		hi := min(lo+stride, r.groupEnd)
		for idx := lo; idx < hi; idx++ {
			f.bmu.Lock()
			fl := f.flights[idx]
			present := f.presentLocked(idx)
			f.bmu.Unlock()
			if fl != nil {
				r.flights[idx] = fl
			}
			if !present {
				f.startRunRecording(ctx, idx, hi-idx, fetchUrgent, false, r.flights)
				break
			}
		}
	}
}

// PrefetchPlaybackRange warms only the open representation at the playhead.
// It shares the file's background admission and never acquires a new link.
func (s *httpSource) PrefetchPlaybackRange(ctx context.Context, offset, length int64) error {
	f := s.f
	if f.e.passThrough() || offset < 0 || length <= 0 || offset >= f.size {
		return core.ErrNotAvailable
	}
	end := offset + min(length, f.size-offset)
	maxRun, _, _ := f.e.tuning()
	maxRun = min(maxRun, max(1, int64(defaultMaxRunBytes)/f.e.block))
	for idx := offset / f.e.block; idx*f.e.block < end; idx++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		if f.diskHas(ctx, idx) {
			continue
		}
		blocks := (end-1)/f.e.block - idx + 1
		data, err := f.block(ctx, idx, fetchPrefetch, min(maxRun, blocks), ctx, nil)
		if err != nil {
			return err
		}
		if !f.diskHas(ctx, idx) {
			// A previously cached foreground block may exist only in memory.
			f.diskPut(idx, data)
			if !f.diskHas(ctx, idx) {
				return core.ErrNotAvailable
			}
		}
	}
	return ctx.Err()
}

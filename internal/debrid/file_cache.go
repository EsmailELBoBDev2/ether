package debrid

import (
	"bytes"
	"context"

	"github.com/braedonsaunders/ether/internal/core"
)

// FullyCached requires each block to carry this opened file's tag and length.
func (s *httpSource) FullyCached(ctx context.Context) bool {
	f := s.f
	cache, ok := f.e.cache.(core.RetainedSegmentPeeker)
	if !ok || f.size <= 0 {
		return false
	}
	for idx := int64(0); idx <= (f.size-1)/f.e.block; idx++ {
		tag, size, present := cache.PeekRetained(ctx, f.id, int(idx), len(f.tag))
		if !present || size != int64(len(f.tag))+f.blockLen(idx) || !bytes.Equal(tag, f.tag[:]) {
			return false
		}
	}
	return ctx.Err() == nil
}

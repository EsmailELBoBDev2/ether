package stream

import (
	"context"
	"encoding/binary"

	"github.com/braedonsaunders/ether/internal/core"
)

// FullyCached checks only the posted volumes and byte ranges that supply the
// opened file. Release totals include unrelated files and repair data.
func (s *source) FullyCached(ctx context.Context) bool {
	cache, ok := s.e.cache.(core.RetainedSegmentPeeker)
	p := s.plan
	// Subplans and encrypted members need additional proof for their backing
	// reads. An unverified layout can also change on the first media read.
	if !ok || p == nil || p.size <= 0 || len(p.sub) != 0 || p.encrypted != nil {
		return false
	}
	lay := p.layout()
	if lay == nil {
		return false
	}
	var covered int64
	for _, pc := range lay.pieces(0, p.size) {
		if !p.isVerified(pc.vol) || pc.bufOff != covered ||
			!p.vols[pc.vol].retainedRange(ctx, cache, s.fo.cacheID, pc.off, pc.n) {
			return false
		}
		covered += pc.n
	}
	return ctx.Err() == nil && covered == p.size && lay == p.layout()
}

func (pf *postedFile) retainedRange(ctx context.Context, cache core.RetainedSegmentPeeker, id string, off, size int64) bool {
	end := off + size
	next := off
	for _, i := range pf.slotsFor(off, size) {
		begin, partEnd, present := pf.retainedSlotRange(ctx, cache, id, i)
		if !present || begin > next || partEnd <= next {
			return false
		}
		next = partEnd
	}
	return next >= end
}

func (pf *postedFile) retainedSlotRange(ctx context.Context, cache core.RetainedSegmentPeeker, id string, i int) (int64, int64, bool) {
	slot := pf.cacheSlot(i)
	prefix, encodedSize, present := cache.PeekRetained(ctx, id, slot, segmentFixedHeaderSize+1024)
	if !present {
		return 0, 0, false
	}
	var refBegin, refSize int64
	reference := len(prefix) == 28 && encodedSize == 28 && string(prefix[:4]) == spanRefMagic
	if reference {
		target := int(binary.LittleEndian.Uint64(prefix[4:]))
		refBegin = int64(binary.LittleEndian.Uint64(prefix[12:]))
		refSize = int64(binary.LittleEndian.Uint64(prefix[20:]))
		if !pf.validSpanTarget(slot, target) {
			return 0, 0, false
		}
		prefix, encodedSize, present = cache.PeekRetained(ctx, id, target, segmentFixedHeaderSize+1024)
		if !present {
			return 0, 0, false
		}
	}
	seg, headerSize, valid := decodeSegmentHeader(prefix, encodedSize)
	if !valid || !seg.rangeExact || seg.untrustedMeta || seg.total > 0 && seg.total <= i {
		return 0, 0, false
	}
	payloadSize := encodedSize - int64(headerSize)
	partEnd := seg.begin + payloadSize
	want := pf.expectedPart(i)
	if reference && (!seg.repairedSpan || seg.begin != refBegin || payloadSize != refSize) {
		return 0, 0, false
	}
	if want.FileSize > 0 && seg.fileSize != want.FileSize && (seg.repairedSpan || seg.fileSize > 0) {
		return 0, 0, false
	}
	if seg.repairedSpan {
		// A repair can cover several slots. Count only this slot's verified
		// byte range, and only while the backing repair record is retained.
		if want.Begin == 0 || seg.begin >= want.Begin || partEnd < want.End {
			return 0, 0, false
		}
		return want.Begin - 1, want.End, true
	}
	if want.Begin > 0 && (seg.begin != want.Begin-1 || partEnd != want.End) ||
		seg.total > 0 && seg.total < pf.file.SegmentCount() ||
		i == 0 && seg.begin != 0 {
		return 0, 0, false
	}
	return seg.begin, partEnd, true
}

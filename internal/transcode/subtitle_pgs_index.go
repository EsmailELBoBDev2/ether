package transcode

import (
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"sort"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
)

// indexedPGSWindow reads only subtitle blocks when the muxer provides a
// provably complete subtitle index. It starts at the last epoch before the
// window and includes its state, even if that epoch began minutes earlier.
func indexedPGSWindow(ctx context.Context, src io.ReaderAt, size int64, track core.StreamInfo, start, end, origin time.Duration) ([]byte, error) {
	layout, err := readSubtitleIndex(ctx, src, size, subtitleIndexMaxCues)
	if err != nil {
		return nil, err
	}
	entry, frame, err := indexedSubtitleTrack(layout.tracks, track.Index, "pgs")
	if err != nil {
		return nil, err
	}
	lines, err := indexedLines(layout.cues, entry.number)
	if err != nil {
		return nil, err
	}
	s := layout.source
	id, from, to, err := s.header(layout.targets[mkvTags], layout.segmentEnd)
	if err != nil || id != mkvTags || to-from > nativeElementLimit {
		return nil, errNoSubtitleIndex
	}
	tags, err := s.read(from, int(to-from))
	if err != nil {
		return nil, err
	}
	if frames, ok := trackFrameCount(tags, entry.uid); !ok || frames != uint64(len(lines)) {
		return nil, errNoSubtitleIndex
	}
	for _, line := range lines {
		if line.at > uint64(1<<63-1)/layout.scale {
			return nil, errNoSubtitleIndex
		}
	}
	at := func(i int) time.Duration { return time.Duration(lines[i].at*layout.scale) - origin }
	first := sort.Search(len(lines), func(i int) bool { return at(i) >= start })
	last := sort.Search(len(lines), func(i int) bool { return at(i) >= end })
	reader := blockReader{
		ctx: ctx, src: src, size: size, head: s.head, segStart: layout.segmentStart,
		track: entry.number, frame: frame, headers: make(map[int64]int64), seen: make(map[int64]struct{}),
	}
	reader.rawLeft.Store(int64(s.left))
	// Read backwards to an independently decodable composition, then write
	// in timestamp order. Memory and reads are bounded for both directions.
	var reversed [][]byte
	replayBytes := 0
	hasPriorComposition := false
	visibleAtStart := false
	for j := first - 1; j >= 0; j-- {
		packet, _, err := reader.line(lines[j])
		if err != nil {
			return nil, err
		}
		if !hasPriorComposition && len(packet) >= 14 && packet[0] == 0x16 {
			hasPriorComposition = true
			visibleAtStart = packet[13] != 0
		}
		replayBytes += len(packet) + 16
		if replayBytes >= subtitleEntryMax {
			return nil, errNoSubtitleIndex
		}
		reversed = append(reversed, packet)
		if pgsEpochStart(packet) {
			break
		}
	}
	if first == last && !visibleAtStart {
		return nil, nil
	}
	var buf bytes.Buffer
	for j := len(reversed) - 1; j >= 0; j-- {
		if err := appendSUPPacket(&buf, reversed[j], at(first-j-1)); err != nil {
			return nil, err
		}
	}
	for j := first; j < last; j++ {
		packet, _, err := reader.line(lines[j])
		if err != nil {
			return nil, err
		}
		if err := appendSUPPacket(&buf, packet, at(j)); err != nil {
			return nil, err
		}
	}
	return buf.Bytes(), nil
}

func pgsEpochStart(packet []byte) bool {
	return len(packet) >= 11 && packet[0] == 0x16 && packet[10]&0x80 != 0
}

func appendSUPPacket(buf *bytes.Buffer, packet []byte, at time.Duration) error {
	return appendSUPSegments(buf, packet, uint32(subtitleClockTicks(at)), 0)
}

func appendSUPSegments(buf *bytes.Buffer, packet []byte, pts, dts uint32) error {
	var header [10]byte
	copy(header[:], "PG")
	binary.BigEndian.PutUint32(header[2:6], pts)
	binary.BigEndian.PutUint32(header[6:10], dts)
	for len(packet) != 0 {
		if len(packet) < 3 {
			return errNoSubtitleIndex
		}
		length := 3 + int(binary.BigEndian.Uint16(packet[1:3]))
		if length > len(packet) || buf.Len()+len(header)+length >= subtitleEntryMax {
			return errNoSubtitleIndex
		}
		buf.Write(header[:])
		buf.Write(packet[:length])
		packet = packet[length:]
	}
	return nil
}

// ImageSubtitleCanvas probes indexed PGS composition metadata without
// extracting a window or scanning the video for the track's first packet.
func (m *Manager) ImageSubtitleCanvas(ctx context.Context, source string, track core.StreamInfo, src io.ReaderAt, size int64) (int, int) {
	key := subtitleCacheKey(source, "pgs-canvas", track.Index)
	if data, ok := m.subtitles.cached(key); ok {
		return pgsCanvasDimensions(data)
	}
	select {
	case m.subtitleSlots() <- struct{}{}:
		defer func() { <-m.subtitleSlots() }()
	default:
		return 0, 0
	}
	data, err := m.subtitles.extractWindow(ctx, key, func(ctx context.Context, buf *bytes.Buffer) error {
		// Cache a deterministic miss too, to avoid repeatedly fetching
		// unsupported or oversized indexes when clients reopen the listing.
		layout, err := readSubtitleIndex(ctx, src, size, 2<<20)
		if err == nil {
			if dimensions := indexedPGSCanvas(ctx, src, size, track, layout); len(dimensions) != 0 {
				buf.Write(dimensions)
			}
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if buf.Len() == 0 {
			buf.WriteByte(0)
		}
		return nil
	})
	if err != nil {
		return 0, 0
	}
	return pgsCanvasDimensions(data)
}

func indexedPGSCanvas(ctx context.Context, src io.ReaderAt, size int64, track core.StreamInfo, layout subtitleIndexLayout) []byte {
	entry, frame, err := indexedSubtitleTrack(layout.tracks, track.Index, "pgs")
	if err != nil {
		return nil
	}
	lines, err := indexedLines(layout.cues, entry.number)
	if err != nil {
		return nil
	}
	reader := blockReader{
		ctx: ctx, src: src, size: size, head: layout.source.head, segStart: layout.segmentStart,
		track: entry.number, frame: frame, headers: make(map[int64]int64), seen: make(map[int64]struct{}),
	}
	reader.rawLeft.Store(512 << 10)
	for _, line := range lines[:min(8, len(lines))] {
		packet, _, err := reader.line(line)
		if err == nil && len(packet) >= 7 && packet[0] == 0x16 {
			return packet[3:7]
		}
	}
	return nil
}

func pgsCanvasDimensions(data []byte) (int, int) {
	if len(data) != 4 {
		return 0, 0
	}
	return int(binary.BigEndian.Uint16(data[:2])), int(binary.BigEndian.Uint16(data[2:]))
}

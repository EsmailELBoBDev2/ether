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
	layout, err := readSubtitleIndex(ctx, src, size)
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
	ticks := uint32(int64(at/time.Second)*90000 + int64(at%time.Second)*90000/int64(time.Second))
	var header [10]byte
	copy(header[:], "PG")
	binary.BigEndian.PutUint32(header[2:6], ticks)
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

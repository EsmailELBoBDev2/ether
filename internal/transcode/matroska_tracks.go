package transcode

import (
	"cmp"
	"context"
	"io"
	"slices"

	"github.com/braedonsaunders/ether/internal/core"
)

// CompleteMatroskaSubtitleTracks supplements a file probe with the track
// declarations in the selected file. A full native probe can fail on video
// or audio parameters even when Tracks describes the subtitles exactly.
func CompleteMatroskaSubtitleTracks(ctx context.Context, src io.ReaderAt, size int64, info *core.MediaInfo) bool {
	if info == nil || info.Estimated || info.Container != "mkv" || size <= 0 {
		return false
	}
	if !info.StreamListIncomplete && slices.ContainsFunc(info.Streams, func(st core.StreamInfo) bool {
		return st.Type == "subtitle" && st.Codec != "" && st.Codec != "unknown"
	}) {
		return false
	}
	s := &nativeSource{ctx: ctx, src: src, size: size, left: DefaultHeaderProbeBudget}
	head, err := s.read(0, int(min(size, nativeHeadBytes)))
	if err != nil {
		return false
	}
	s.head = head
	header, err := s.matroska(true)
	if err != nil || ctx.Err() != nil {
		return false
	}

	probed := make(map[int]int, len(info.Streams))
	for i, st := range info.Streams {
		if st.External || st.Index < 0 || st.Index >= len(header.Streams) {
			return false
		}
		h := header.Streams[st.Index]
		if h.Type != st.Type || (h.Codec != "" && st.Codec != "" && st.Codec != "unknown" && core.SubtitleCodecName(h.Codec) != core.SubtitleCodecName(st.Codec)) {
			return false
		}
		probed[st.Index] = i
	}

	streams := slices.Clone(info.Streams)
	changed, complete := false, true
	for _, h := range header.Streams {
		if h.Type == "" {
			continue // data and metadata occupy an index but aren't published
		}
		i, found := probed[h.Index]
		if h.Type == "subtitle" && h.Codec != "" {
			switch {
			case !found:
				streams = append(streams, h)
				changed = true
			case streams[i].Codec == "" || streams[i].Codec == "unknown":
				streams[i].Codec = h.Codec
				streams[i].ContainerTrackID = h.ContainerTrackID
				changed = true
			}
		} else if !found {
			complete = false
		}
	}
	if !changed {
		return false
	}
	slices.SortFunc(streams, func(a, b core.StreamInfo) int { return cmp.Compare(a.Index, b.Index) })
	info.Streams = streams
	info.StreamListIncomplete = !complete
	info.StreamListIncomplete = !probeCompleteMode(info, false)
	return true
}

func matroskaTrackList(data []byte) (*core.MediaInfo, error) {
	tracks, err := mkvTracksOf(data)
	if err != nil {
		return nil, err
	}
	list := &core.MediaInfo{}
	for _, t := range tracks {
		if !t.demuxed() {
			continue
		}
		i := len(list.Streams)
		st := core.StreamInfo{Index: i}
		switch t.kind {
		case mkvVideoTrack:
			st.Type = "video"
		case mkvAudioTrack:
			st.Type = "audio"
		case mkvSubtitleTrack:
			st.Type = "subtitle"
			if track, ok, _ := t.stream(i); ok {
				st = track
			}
		}
		list.Streams = append(list.Streams, st)
	}
	return list, nil
}

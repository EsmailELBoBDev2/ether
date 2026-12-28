package transcode

import (
	"bytes"
	"encoding/binary"
	"strings"
	"time"
)

// RepeatHEVCPicture builds a hold from the source IDR without a new
// sample description. Unknown layouts, encrypted samples and dependent
// pictures cannot be used to keep a decoder alive.
func RepeatHEVCPicture(init, media []byte, duration time.Duration, silence []byte) []byte {
	tracks, err := ParseDASHInit(init)
	if err != nil || len(tracks) != 2 || len(silence) == 0 || duration <= 0 || duration > 3*time.Second {
		return nil
	}
	var video, audio DASHTrack
	for _, tr := range tracks {
		if tr.Kind == "video" {
			video = tr
		} else {
			audio = tr
		}
	}
	if !(strings.HasPrefix(video.Codec, "hvc1") || strings.HasPrefix(video.Codec, "hev1")) || video.Timescale == 0 || audio.Timescale != 48000 || audio.Channels != 2 || audio.Codec != "mp4a.40.2" {
		return nil
	}
	boxes, err := readBoxes(media, 0, len(media))
	if err != nil {
		return nil
	}
	var sample []byte
	for i, b := range boxes {
		if b.typ != "moof" || i+1 == len(boxes) || boxes[i+1].typ != "mdat" {
			continue
		}
		f, err := parseFMP4FragmentLayout(media, b, boxes[i+1], video.ID)
		if err != nil {
			return nil
		}
		for _, r := range f.runs {
			if len(r.samples) > 0 {
				sample = media[r.start : r.start+r.samples[0].size]
				break
			}
		}
		if sample != nil {
			break
		}
	}
	idr := false
	for rest := sample; len(rest) > 0; {
		if len(rest) < 6 {
			return nil
		}
		n := int(binary.BigEndian.Uint32(rest))
		if n < 2 || n > len(rest)-4 {
			return nil
		}
		kind := (rest[4] >> 1) & 63
		if kind < 32 {
			if kind != 19 && kind != 20 {
				return nil
			}
			idr = true
		}
		rest = rest[n+4:]
	}
	if !idr {
		return nil
	}
	var out []byte
	for _, tr := range []DASHTrack{video, audio} {
		start, d, ok := FMP4TrackSpan(media, tr.ID, tr.DefaultDuration, 0)
		if !ok || d <= 0 || start < 0 {
			return nil
		}
		frag := audioFragment{track: tr.ID, base: start + d, hasFlags: true, flags: 0x02000000}
		data := sample
		ticks := uint32((duration*time.Duration(tr.Timescale) + time.Second/2) / time.Second)
		if tr.Kind == "video" {
			frag.samples = []fragSample{{dur: ticks, size: uint32(len(data))}}
		} else {
			frames := int(ticks / 1024)
			if frames == 0 || ticks%1024 != 0 {
				return nil
			}
			data = bytes.Repeat(silence, frames)
			for range frames {
				frag.samples = append(frag.samples, fragSample{dur: 1024, size: uint32(len(silence))})
			}
		}
		out = append(out, frag.moof()...)
		out = binary.BigEndian.AppendUint32(out, uint32(len(data)+8))
		out = append(out, "mdat"...)
		out = append(out, data...)
	}
	return out
}

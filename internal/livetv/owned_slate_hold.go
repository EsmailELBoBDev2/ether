package livetv

import (
	"bytes"
	"time"

	"github.com/braedonsaunders/ether/internal/transcode"
)

// repeatTS keeps the source's tables, parameter sets and complete opening
// IDR. Replaying a converted picture, even in HEVC, can strand the decoder.
func repeatTS(seg *ownedSegment, dur time.Duration) *slateClip {
	b := seg.data
	pics := readTSPictures(b, "hevc")
	if !pics.opens || pics.first < 0 || len(seg.format.audio) != 1 {
		return nil
	}
	a := seg.format.audio[0]
	if a.codec != "aac" || a.rate != 48000 || a.channels != 2 {
		return nil
	}
	var video, es []byte
	var pts uint64
	for i := pics.first; i+tsPacket <= len(b); i += tsPacket {
		pkt := b[i : i+tsPacket]
		if int(pkt[1]&31)<<8|int(pkt[2]) != pics.pid {
			continue
		}
		pl := tsPayload(pkt)
		if pkt[1]&64 != 0 {
			if len(video) > 0 {
				break
			}
			if len(pl) < 14 || pl[7]&128 == 0 || 9+int(pl[8]) > len(pl) {
				return nil
			}
			pts = parsePESTime(pl[9:14])
			pl = pl[9+int(pl[8]):]
		}
		video = append(video, pkt...)
		es = append(es, pl...)
	}
	var vps, sps, pps, idr bool
	for i := 0; i+5 < len(es); i++ {
		if es[i] != 0 || es[i+1] != 0 || es[i+2] != 1 {
			continue
		}
		switch (es[i+3] >> 1) & 63 {
		case 32:
			vps = true
		case 33:
			sps = true
		case 34:
			pps = true
		case 19, 20:
			idr = true
		}
	}
	desc, _ := pictureDescription(es, "hevc")
	if !vps || !sps || !pps || !idr || !bytes.Equal(desc, pics.description) {
		return nil
	}
	// Carry the input's continuity counters across the boundary.
	cc := map[uint16]byte{}
	for i := 0; i+tsPacket <= len(b); i += tsPacket {
		pkt := b[i : i+tsPacket]
		if pkt[3]&16 != 0 {
			cc[uint16(pkt[1]&31)<<8|uint16(pkt[2])] = pkt[3] & 15
		}
	}
	data := append(pics.tables, video...)
	// One silent AAC-LC access unit per 1024 samples. Keep complete frames
	// and time the next hold from the actual sample count.
	frames := (dur*48000/time.Second + 512) / 1024
	if frames <= 0 {
		return nil
	}
	for i := range frames {
		pkt := bytes.Repeat([]byte{0xff}, tsPacket)
		pkt[0], pkt[1], pkt[2], pkt[3] = 0x47, 0x40|byte(a.pid>>8), byte(a.pid), 0x30
		payload := []byte{0, 0, 1, 0xc0, 0, 21, 0x80, 0x80, 5, 0x21, 0, 1, 0, 1,
			0xff, 0xf1, 0x4c, 0x80, 1, 0xbf, 0xfc, 0x21, 0x10, 0, 0, 0, 0x1c}
		shiftPESTime(payload[9:14], int64(pts)+int64(i)*1920)
		pkt[4], pkt[5] = byte(tsPacket-5-len(payload)), 0
		copy(pkt[tsPacket-len(payload):], payload)
		data = append(data, pkt...)
	}
	return &slateClip{ext: "ts", data: shiftTS(data, int64(seg.dur.Seconds()*90000+0.5), cc), dur: frames * 1024 * time.Second / 48000}
}

func (t *ownedTimeline) holdHEVCLocked(seg *ownedSegment) *slateClip {
	dur := min(2*time.Second, t.target)
	if seg.ext == "ts" {
		return repeatTS(seg, dur)
	}
	if seg.mapRes == "" {
		return nil
	}
	init := t.resources[seg.mapRes].data
	frames := (dur*48000/time.Second + 512) / 1024
	dur = frames * 1024 * time.Second / 48000
	silence := []byte{0x21, 0x10, 0, 0, 0, 0x1c}
	data := transcode.RepeatHEVCPicture(init, seg.data, dur, silence)
	if data == nil {
		return nil
	}
	return &slateClip{ext: "m4s", dur: dur, data: data, initRes: seg.mapRes, scales: mp4Timescales(init)}
}

package livetv

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/transcode"
)

type overlongRelayCut struct {
	playlist mediaPlaylist
	segment  playlistSegment
	data     []byte
	init     []byte
}

func (*overlongRelayCut) Error() string { return "live copy cut exceeds the playlist target" }

// relayCopyInput is a private HLS input for the replacement encoder.
// Starting at the rejected cut in the existing muxer's output preserves
// the media and avoids reopening the provider at an approximate position.
type relayCopyInput struct {
	origin  *localRelayOrigin
	opening *overlongRelayCut
	served  atomic.Bool
}

func (in *relayCopyInput) serve(w http.ResponseWriter, r *http.Request, name string) {
	if name == "index.m3u8" {
		m := in.opening.playlist
		if len(m.segments) > 0 && !in.served.Swap(true) {
			in.writePlaylist(w, m)
			return
		}
		in.servePlaylist(w, r)
		return
	}
	n, ok := transcode.ParseSegmentName(name)
	if !ok || strings.Contains(name, "/") {
		http.NotFound(w, r)
		return
	}
	if name == in.opening.segment.uri {
		_, _ = w.Write(in.opening.data)
		return
	}
	if name == in.opening.segment.mapURI && len(in.opening.init) > 0 {
		w.Header().Set("Content-Type", "video/mp4")
		_, _ = w.Write(in.opening.init)
		return
	}
	in.origin.hls.ServeSegment(w, r, n)
}

// The encoder can open this input while the exact first unaired cut is
// still being written. Wait for the copy muxer to close it before serving.
func (in *relayCopyInput) servePlaylist(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	for ctx.Err() == nil {
		body, _, err := in.origin.media(ctx)
		if err != nil {
			break
		}
		m, ok := parseMediaPlaylist(body, nil)
		if !ok {
			break
		}
		if len(m.segments) > 0 && m.segments[len(m.segments)-1].msn >= in.opening.segment.msn {
			if !in.served.Load() && m.segments[0].msn > in.opening.segment.msn {
				break
			}
			in.served.Store(true)
			in.writePlaylist(w, m)
			return
		}
		if m.ended || !sleepCtx(ctx, 100*time.Millisecond) {
			break
		}
	}
	http.Error(w, "copy playlist unavailable", http.StatusServiceUnavailable)
}

func (in *relayCopyInput) writePlaylist(w http.ResponseWriter, m mediaPlaylist) {
	from := slices.IndexFunc(m.segments, func(seg playlistSegment) bool {
		return seg.msn >= in.opening.segment.msn
	})
	if from < 0 {
		http.Error(w, "copy playlist unavailable", http.StatusServiceUnavailable)
		return
	}
	segments := m.segments[from:]
	var out strings.Builder
	target := m.target
	for _, seg := range segments {
		target = max(target, segmentHLSTarget(seg.dur))
	}
	fmt.Fprintf(&out, "#EXTM3U\n#EXT-X-VERSION:7\n#EXT-X-TARGETDURATION:%d\n#EXT-X-MEDIA-SEQUENCE:%d\n",
		target.Round(time.Second)/time.Second, segments[0].msn)
	var previousMap string
	for _, seg := range segments {
		if seg.disc {
			out.WriteString("#EXT-X-DISCONTINUITY\n")
		}
		if seg.mapURI != "" && seg.mapURI != previousMap {
			fmt.Fprintf(&out, "#EXT-X-MAP:URI=%q\n", seg.mapURI)
			previousMap = seg.mapURI
		}
		fmt.Fprintf(&out, "#EXTINF:%.6f,\n%s\n", seg.dur.Seconds(), seg.uri)
	}
	if m.ended {
		out.WriteString("#EXT-X-ENDLIST\n")
	}
	w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
	_, _ = io.WriteString(w, out.String())
}

func (p *relayProducer) openCopyCut(target time.Duration) *overlongRelayCut {
	p.mu.Lock()
	hls, copyMode := p.hls, p.dec.VideoCopy
	p.mu.Unlock()
	open, ok := hls.(interface{ RelayOpenCopyCut() (int64, time.Duration) })
	if !copyMode || !ok || p.ingest.lastMSN < 0 {
		return nil
	}
	n, dur := open.RelayOpenCopyCut()
	// The ingest must have queued every cut before the open one. Allow
	// some slack for muxer timestamps and audio leading the video.
	if n != p.ingest.lastMSN+1 || dur <= target+500*time.Millisecond {
		return nil
	}
	return &overlongRelayCut{segment: playlistSegment{msn: n, dur: dur}}
}

func (p *relayProducer) reencodeFromCut(ctx context.Context, cut *overlongRelayCut) bool {
	p.launchMu.Lock()
	defer p.launchMu.Unlock()
	p.mu.Lock()
	if p.closed || !p.dec.VideoCopy {
		p.mu.Unlock()
		return false
	}
	sourceInfo, sourceDecision := p.info, p.dec
	source, ok := p.ingest.origin.(*localRelayOrigin)
	stopCopy := p.cancel
	p.mu.Unlock()
	if !ok {
		return false
	}
	ss := p.sess.Load()
	grant := p.s.sessionGrant(ss)
	inputURL, err := p.s.relayInput(ss)
	base, _, hasRoot := strings.Cut(inputURL, "/0/")
	if grant == nil || err != nil || !hasRoot {
		return false
	}
	next, ok := p.reencodeDecision()
	if !ok {
		return false
	}
	target := p.tl.targetDuration()
	if target <= 0 {
		return false
	}
	cutDuration := min(target, p.s.latencyPolicy().SegmentDuration())
	p.dropHedge()
	input := &relayCopyInput{origin: source, opening: cut}
	grant.copyFallback.Store(input)

	inputInfo := liveRelayInfo(sourceInfo, sourceDecision)
	inputInfo.Container = "hls"
	encode := next
	encode.AudioStream = -1
	for _, stream := range inputInfo.Streams {
		if stream.Type == "audio" {
			encode.AudioStream = stream.Index
			break
		}
	}
	encode.BurnSubtitles, encode.SubtitleStream = false, -1
	p.mu.Lock()
	p.gen++
	id := fmt.Sprintf("livetv-%s-%d", ss.info.ID, p.gen)
	p.mu.Unlock()
	budget, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	hls, stop, err := p.s.startOwnedHLS(budget, ss, core.HLSRequest{
		SessionID: id, InputURL: base + "/copy-fallback/index.m3u8",
		LiveInput: true, OwnedRelay: true, LiveKeyframeInput: true, LiveFromBacklog: true, LiveEndOnEOF: true,
		SegmentDuration: cutDuration,
		Info:            inputInfo, Decision: encode, MultiviewGroup: ss.caps.MultiviewGroup,
	})
	if err != nil {
		grant.copyFallback.CompareAndSwap(input, nil)
		p.log.Warn("owned relay could not re-encode the overlong cut", Diagnose("relay_escalate", err).LogAttrs()...)
		return false
	}
	stopBoth := func() {
		stop()
		grant.copyFallback.CompareAndSwap(input, nil)
		stopCopy()
		source.hls.Close()
	}
	if err := p.adoptRelay(id, hls, stopBoth, sourceInfo, next, cutDuration, false, true); err != nil {
		return false
	}
	p.noteRelayEscalation("keyframe", cut.segment.dur)
	p.log.Warn("owned relay re-encoding from the overlong cut", "duration", cut.segment.dur, "target", target)
	return true
}

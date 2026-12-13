package transcode

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/braedonsaunders/ether/internal/subtitles"
)

// HasTextSubtitle reports tracks attached to this playback's source read.
func (s *Session) HasTextSubtitle(index int) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.textSubtitleSource == "" {
		return false
	}
	for _, track := range s.textSubtitleStreams {
		if track == index {
			return true
		}
	}
	return false
}

// ServeTextSubtitlePlaylist follows the video plan, including its ramp and
// discontinuities. Each subtitle fragment is fetched independently, so native
// HLS clients never wait for a complete sidecar or retain an incomplete one.
func (s *Session) ServeTextSubtitlePlaylist(w http.ResponseWriter, r *http.Request, index int) {
	if !s.HasTextSubtitle(index) {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	s.mu.Lock()
	if (s.measuredMKV || s.liveInput && s.total == 0) && s.liveTarget == 0 {
		s.mu.Unlock()
		w.Header().Set("Retry-After", "1")
		http.Error(w, "subtitle timeline unavailable", http.StatusServiceUnavailable)
		return
	}
	lines := strings.Split(string(s.renderPlaylistLocked(0)), "\n")
	s.mu.Unlock()
	var body strings.Builder
	for _, line := range lines {
		if strings.HasPrefix(line, "#EXT-X-MAP:") || line == "#EXT-X-INDEPENDENT-SEGMENTS" {
			continue
		}
		if line != "" && line[0] != '#' {
			n, ok := ParseSegmentName(line)
			if !ok {
				http.Error(w, "subtitle timeline unavailable", 503)
				return
			}
			line = fmt.Sprintf("%05d.vtt", n)
		}
		body.WriteString(line + "\n")
	}
	w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
	if r.Method != http.MethodHead {
		_, _ = w.Write([]byte(body.String()))
	}
}

// demandSubtitleLocked records that a client waits for subtitle segment n and
// lets the encoder reach it: a paused run resumes, and a run the throttle
// stopped restarts where it stopped (never at n, which would seek the video
// away from the player). The demand steers only the video rendition the
// player last requested (wantTrack). A request behind the playhead, past
// subtitleLeadLimit, or for media another rendition is about to produce
// waits as before; the video requests that follow move the encoder there.
func (s *Session) demandSubtitleLocked(n int) {
	if s.closed || s.liveInput || s.m == nil || s.m.opts.maxAhead <= 0 || s.segDur <= 0 || s.wantTrack < 0 || s.wantTrack >= len(s.done) {
		return
	}
	limit := s.subtitleLeadLimit()
	if n <= s.lastReq || n > s.lastReq+limit {
		return
	}
	if r := s.cur; r != nil && !r.finished && !r.stopped && (r.track != s.wantTrack || n < r.startSeg) {
		return
	}
	want := s.subtitleWant
	valid := !s.subtitleWantAt.IsZero() && time.Since(s.subtitleWantAt) <= subtitleDemandTTL && s.subtitleTrack == s.wantTrack && want > s.lastReq && want <= s.lastReq+limit
	if !valid || n > want {
		s.subtitleWant = n
	}
	s.subtitleTrack = s.wantTrack
	s.subtitleWantAt = time.Now()
	if s.pendingStart || s.headerRecovering || s.liveRecovering {
		return
	}
	s.throttleLocked()
}

// ServeTextSubtitleSegment uses cues collected by playback when available.
// Seekable sources can supply a missing window independently of video.
func (s *Session) ServeTextSubtitleSegment(w http.ResponseWriter, r *http.Request, index, n int) {
	if !s.HasTextSubtitle(index) || n < 0 {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	ctx, cancel := context.WithTimeout(r.Context(), s.m.opts.segmentTimeout)
	defer cancel()
	type windowResult struct {
		cues []subtitles.Cue
		err  error
	}
	var extraction <-chan windowResult
	var sourceDir string
	var from, to time.Duration
	var cues []subtitles.Cue
	var extractErr error
	var attempted bool
waitForWindow:
	for {
		s.mu.Lock()
		if s.closed || !slices.Contains(s.textSubtitleStreams, index) || (s.total > 0 && n >= s.total) {
			s.mu.Unlock()
			http.NotFound(w, r)
			return
		}
		if attempted && s.textSubtitleDir(index) != sourceDir {
			s.mu.Unlock()
			http.NotFound(w, r)
			return
		}
		ready := false
		for _, track := range s.done {
			if track[n] {
				ready = true
				break
			}
		}
		from, to = s.segStart(n), s.segStart(n+1)
		if s.measuredMKV && n < len(s.measuredMKVCuts) {
			cut := s.measuredMKVCuts[n]
			from, to = cut.start, cut.end
		} else if s.plan == nil && s.info.Duration > from {
			to = min(to, s.info.Duration)
		}
		track := findStream(s.info, index, "subtitle")
		if track == nil || from < 0 || to < from || to-from > 3*time.Minute {
			s.mu.Unlock()
			http.NotFound(w, r)
			return
		}
		canExtract := s.seekableTextSubtitles && !s.liveInput && !s.archiveInput && s.info.Duration > from && to > from &&
			(!s.measuredMKV || n < len(s.measuredMKVCuts))
		canConfirmSilence := canExtract && canProbeSubRipWindow(s.info, track)
		changed := s.changed
		if ready {
			dir := s.textSubtitleDir(index)
			s.mu.Unlock()
			collected, err := s.TextSubtitleCues(index, from, to)
			if err != nil {
				http.NotFound(w, r)
				return
			}
			if !canConfirmSilence {
				cues = collected
				break
			}
			collected = cuesInSegment(collected, from, to)
			// The video muxer can finish this segment before FFmpeg writes
			// its separate subtitle output, especially on the first segment
			// after a seek. Prefer the packet probe for an empty window where
			// it can stop at the video clock even during long stretches of silence.
			// If that probe already ended without cues, the collected window is
			// the best answer; waiting would only hold the player until timeout.
			if len(collected) > 0 || (attempted && extraction == nil) {
				cues = collected
				break
			}
			s.mu.Lock()
			if s.closed || s.textSubtitleDir(index) != dir {
				s.mu.Unlock()
				http.NotFound(w, r)
				return
			}
		}
		if ctx.Err() == nil {
			s.demandSubtitleLocked(n)
		}
		if !attempted && ctx.Err() == nil && canExtract {
			input := runSpec{Input: s.input, InputHeaders: s.inputHeaders, Info: s.info}
			lease, duration := s.inputLease, s.info.Duration
			sourceDir = s.textSubtitleDir(index)
			attempted = true
			result := make(chan windowResult, 1)
			extraction = result
			// The encoder may publish the same window while this read is
			// waiting for source bytes. Keep listening for encoder progress.
			go func(from, to time.Duration) {
				cues, err := s.readTextSubtitleWindow(ctx, input, lease, sourceDir, index, from, to, duration)
				result <- windowResult{cues, err}
			}(from, to)
			defer func() {
				cancel()
				if extraction != nil {
					<-extraction
				}
			}()
		}
		var closed <-chan struct{}
		if s.encoder != nil {
			closed = s.encoder.cancel
		}
		s.mu.Unlock()
		select {
		case <-closed:
			http.NotFound(w, r)
			return
		case <-ctx.Done():
			if r.Context().Err() == nil {
				if extractErr != nil && !errors.Is(extractErr, context.DeadlineExceeded) {
					http.Error(w, "subtitle track unavailable", http.StatusBadGateway)
				} else {
					http.Error(w, "subtitle window timed out", http.StatusGatewayTimeout)
				}
			}
			return
		case <-changed:
		case result := <-extraction:
			extraction = nil
			extractErr = result.err
			if extractErr != nil {
				continue
			}
			s.mu.Lock()
			valid := !s.closed && (s.encoder == nil || !s.encoder.isSealed()) &&
				slices.Contains(s.textSubtitleStreams, index) && s.textSubtitleDir(index) == sourceDir
			s.mu.Unlock()
			if !valid {
				http.NotFound(w, r)
				return
			}
			cues = result.cues
			break waitForWindow
		}
	}
	sort.SliceStable(cues, func(i, j int) bool { return cues[i].Start < cues[j].Start })
	// fMP4 timestamps and subtitle cues use the title clock. TS's child muxer
	// adds 1.4 seconds to that clock (the usual HLS transport offset).
	s.mu.Lock()
	offset := int64(0)
	if s.container == ContainerMPEGTS {
		offset = 126000
	}
	ass := false
	if track := findStream(s.info, index, "subtitle"); track != nil {
		ass = assCodec(track.Codec)
	}
	s.mu.Unlock()
	if ass {
		cues = mergeRepeatedCues(cues)
	}
	body := subtitles.RenderVTT(cuesInSegment(cues, from, to))
	body = strings.Replace(body, "WEBVTT\n", "WEBVTT\nX-TIMESTAMP-MAP=LOCAL:00:00:00.000,MPEGTS:"+strconv.FormatInt(offset, 10)+"\n", 1)
	w.Header().Set("Content-Type", "text/vtt; charset=utf-8")
	if r.Method != http.MethodHead {
		_, _ = w.Write([]byte(body))
	}
}

// HLS carries the complete cue in each segment it intersects. A cue touching
// only an edge belongs to the adjacent segment.
func cuesInSegment(cues []subtitles.Cue, from, to time.Duration) []subtitles.Cue {
	return slices.DeleteFunc(cues, func(c subtitles.Cue) bool {
		return c.Start >= to || c.End <= from
	})
}

func assCodec(codec string) bool {
	return codec == "ass" || codec == "ssa"
}

// mergeRepeatedCues joins cues with the same text that overlap or touch.
// ASS karaoke and typesetting repeat one line as many timed events (one per
// syllable or animation step); without their styling, WebVTT would stack the
// same words several times. Only ASS and SSA tracks are merged: in SubRip or
// WebVTT a repeated line is the author's. Cues must be sorted by start.
func mergeRepeatedCues(cues []subtitles.Cue) []subtitles.Cue {
	out := make([]subtitles.Cue, 0, len(cues))
	last := make(map[string]int, len(cues))
	for _, cue := range cues {
		if i, ok := last[cue.Text]; ok && cue.Start <= out[i].End {
			out[i].End = max(out[i].End, cue.End)
			continue
		}
		last[cue.Text] = len(out)
		out = append(out, cue)
	}
	return out
}

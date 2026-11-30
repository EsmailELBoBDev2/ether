package transcode

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/mediaproc"
)

func TestMeasuredArchiveHLSMidGOP(t *testing.T) {
	for _, tc := range []struct {
		name    string
		gop     string
		trim    time.Duration
		hls     bool
		openGOP bool
	}{
		{name: "hls_input", gop: "48", hls: true},
		{name: "ts_input_with_provider_trim", gop: "72", trim: 250 * time.Millisecond},
		{name: "recovery_point_opening", gop: "48", openGOP: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newRealEnv(t, WithoutHWDetection())
			encode := []string{"-c:v", "libx264", "-threads", "2", "-preset", "veryfast",
				"-s", "160x90", "-g", tc.gop, "-sc_threshold", "0", "-bf", "2", "-c:a", "aac"}
			if tc.openGOP {
				encode = append(encode, "-x264-params", "open-gop=1", "-forced-idr", "1",
					"-force_key_frames", "5,10,15")
			}
			e.gen(t, "full.ts", 19, encode...)
			run := func(bin string, args ...string) []byte {
				t.Helper()
				out, err := mediaproc.CommandContext(t.Context(), 30*time.Second, bin, args...).CombinedOutput()
				if err != nil {
					t.Fatalf("%v: %v\n%s", args, err, out)
				}
				return out
			}
			full := filepath.Join(e.dir, "full.ts")
			positions := strings.Split(string(run(e.ffprobe, "-v", "error", "-select_streams", "v:0",
				"-show_entries", "packet=pos", "-of", "csv=p=0", full)), "\n")
			// Cut one second into the source at a TS video PES, without its
			// first keyframe or parameter sets.
			cut := positions[25]
			if tc.openGOP {
				keys := string(run(e.ffprobe, "-v", "error", "-select_streams", "v:0",
					"-show_entries", "packet=pos,flags", "-of", "csv=p=0", full))
				// The first keyframe is the encoder's opening IDR.
				// Cut at the next keyframe, which is an open-GOP I picture.
				seen := 0
				for _, line := range strings.Split(keys, "\n") {
					pos, flags, _ := strings.Cut(line, ",")
					if strings.HasPrefix(flags, "K") {
						seen++
						if seen == 2 {
							cut = pos
							break
						}
					}
				}
				if seen < 2 {
					t.Fatal("fixture lacks a second keyframe")
				}
			}
			pos, err := strconv.Atoi(strings.Split(cut, ",")[0])
			if err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(full)
			if err != nil {
				t.Fatal(err)
			}
			const playlist = "#EXTM3U\n#EXT-X-VERSION:3\n#EXT-X-TARGETDURATION:18\n#EXTINF:18.0,\nmid.ts\n#EXT-X-ENDLIST\n"
			allowEOF := make(chan struct{})
			finishInput := sync.OnceFunc(func() { close(allowEOF) })
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/source.m3u8" {
					w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
					_, _ = fmt.Fprint(w, playlist)
					return
				}
				w.Header().Set("Content-Type", "video/mp2t")
				_ = http.NewResponseController(w).Flush()
				_, _ = w.Write(data[pos:])
				_ = http.NewResponseController(w).Flush()
				select {
				case <-allowEOF:
				case <-r.Context().Done():
				}
			}))
			defer upstream.Close()
			defer finishInput()
			url := upstream.URL + "/mid.ts"
			if tc.hls {
				url = upstream.URL + "/source.m3u8"
			}
			warnings := run(e.ffprobe, "-v", "error", "-analyzeduration", "3000000", "-show_entries", "stream=codec_name", url)
			if !tc.openGOP && !bytes.Contains(warnings, []byte("non-existing PPS")) {
				t.Fatal("fixture must begin without H.264 parameter sets")
			}
			if tc.openGOP {
				trace := firstArchiveVideoPacket(t, run, e.ffmpeg, url)
				if !strings.Contains(trace, "key frame") || !strings.Contains(trace, "Recovery Point") ||
					!strings.Contains(trace, "00001 = 1") || strings.Contains(trace, "00101 = 5") {
					t.Fatalf("fixture must start on a recovery-point non-IDR picture:\n%s", trace)
				}
			}
			info, err := e.m.ProbeLive(t.Context(), url)
			if err != nil {
				t.Fatal(err)
			}
			info.Duration, info.Keyframes = 18*time.Second-tc.trim, nil
			s := startSession(t, e.m, core.HLSRequest{
				SessionID: "measured-archive", InputURL: url, Info: *info,
				ArchiveInput: true, MeasuredArchive: true, SegmentDuration: 4 * time.Second,
				Decision: core.Decision{Kind: core.DecisionRemux, Container: ContainerMPEGTS,
					VideoCopy: true, AudioCopy: true, AudioStream: pickAudio(*info, -1).Index},
				OpenArchiveRange: func(_ context.Context, offset time.Duration) (core.ArchiveRangeInput, error) {
					if offset != 0 {
						return core.ArchiveRangeInput{}, fmt.Errorf("unexpected restart at %v", offset)
					}
					return core.ArchiveRangeInput{URL: url, Trim: tc.trim}, nil
				},
			})
			t.Cleanup(func() { _ = s.Close() })
			readPlaylist := func() string {
				t.Helper()
				rec := httptest.NewRecorder()
				s.ServePlaylist(rec, httptest.NewRequest(http.MethodGet, "/start.m3u8", nil))
				if rec.Code != http.StatusOK {
					t.Fatalf("playlist status %d: %s", rec.Code, rec.Body.String())
				}
				return rec.Body.String()
			}
			first := readPlaylist()
			if strings.Contains(first, "#EXT-X-ENDLIST") || !strings.Contains(first, "#EXTINF:") {
				t.Fatalf("archive did not publish its completed prefix before EOF: %s", first)
			}
			finishInput()
			waitFor(t, "archive EOF", s.ArchiveRangeComplete)
			final := readPlaylist()
			_, prefix, _ := strings.Cut(first, "#EXTINF:")
			_, finalEntries, _ := strings.Cut(final, "#EXTINF:")
			if !strings.Contains(final, "#EXT-X-PLAYLIST-TYPE:EVENT\n") ||
				!strings.Contains(final, "#EXT-X-START:TIME-OFFSET=0,PRECISE=YES\n") ||
				!strings.HasSuffix(final, "#EXT-X-ENDLIST\n") || !strings.HasPrefix(finalEntries, prefix) {
				t.Fatalf("archive entries changed or missing EVENT tags:\n%s\n%s", first, final)
			}
			target := func(body string) float64 {
				_, value, _ := strings.Cut(body, "#EXT-X-TARGETDURATION:")
				value, _, _ = strings.Cut(value, "\n")
				n, _ := strconv.Atoi(value)
				return float64(n)
			}
			parsed := parseFFmpegPlaylist([]byte(final))
			if len(parsed.entries) <= len(parseFFmpegPlaylist([]byte(first)).entries) ||
				len(parsed.entries) < 3 || target(first) != target(final) {
				t.Fatalf("incomplete archive or unstable target: %s", final)
			}
			var measuredSpan time.Duration
			for n, entry := range parsed.entries {
				declared := entry.dur.Seconds()
				measuredSpan += entry.dur
				if entry.name != s.segName(n) {
					t.Fatalf("segment %d missing its generation-scoped URI: %s", n, entry.name)
				}
				if declared > target(final) {
					t.Fatalf("segment %d duration %v exceeds target %v", n, declared, target(final))
				}
				out := e.writeTemp(t, fmt.Sprintf("segment-%d.ts", n), fetch(t, s, n))
				run(e.ffmpeg, "-v", "error", "-xerror", "-i", out, "-f", "null", "-")
				packet := firstArchiveVideoPacket(t, run, e.ffmpeg, out)
				sps, pps, idr := strings.Index(packet, "Sequence Parameter Set"),
					strings.Index(packet, "Picture Parameter Set"), strings.Index(packet, "00101 = 5")
				if sps < 0 || pps < sps || idr < pps || strings.Contains(packet, "Supplemental Enhancement Information") {
					t.Fatalf("segment %d must start with SPS/PPS and an IDR:\n%s", n, packet)
				}
				b := run(e.ffprobe, "-v", "error", "-show_entries", "packet=codec_type,pts_time,duration_time", "-of", "json", out)
				video, audio, end := archivePacketTimes(t, b)
				if n == 0 && (audio < video || audio > video+0.05) {
					t.Fatalf("first audio PTS %.3f and first video PTS %.3f differ", audio, video)
				}
				real := end - min(video, audio)
				if math.Abs(declared-real) > 0.10 {
					t.Fatalf("segment %d duration %.3fs, measured %.3fs", n, declared, real)
				}
			}
			if !s.HasBufferedPosition(measuredSpan-time.Millisecond) || s.HasBufferedPosition(measuredSpan) {
				t.Fatalf("buffered seek boundary does not follow the %.3fs playlist", measuredSpan.Seconds())
			}
			if rec := get(t, s, len(parsed.entries)); rec.Code != http.StatusNotFound {
				t.Fatalf("unlisted segment status = %d", rec.Code)
			}
		})
	}
}

func firstArchiveVideoPacket(t *testing.T, run func(string, ...string) []byte, ffmpeg, input string) string {
	t.Helper()
	trace := string(run(ffmpeg, "-v", "info", "-i", input, "-map", "0:v:0", "-c:v", "copy",
		"-bsf:v", "trace_headers", "-frames:v", "1", "-f", "null", "-"))
	_, packet, found := strings.Cut(trace, "Packet:")
	if !found {
		t.Fatal("no video packet in trace")
	}
	return packet
}

func archivePacketTimes(t *testing.T, data []byte) (video, audio, end float64) {
	t.Helper()
	var probe struct {
		Packets []struct {
			Type     string `json:"codec_type"`
			PTS      string `json:"pts_time"`
			Duration string `json:"duration_time"`
		}
	}
	if err := json.Unmarshal(data, &probe); err != nil {
		t.Fatal(err)
	}
	video, audio = math.Inf(1), math.Inf(1)
	for _, p := range probe.Packets {
		pts, err := strconv.ParseFloat(p.PTS, 64)
		if err != nil {
			t.Fatal(err)
		}
		dur, _ := strconv.ParseFloat(p.Duration, 64)
		switch p.Type {
		case "video":
			video = min(video, pts)
		case "audio":
			audio = min(audio, pts)
		}
		end = max(end, pts+dur)
	}
	if math.IsInf(video, 1) || math.IsInf(audio, 1) {
		t.Fatal("segment must carry both audio and video")
	}
	return video, audio, end
}

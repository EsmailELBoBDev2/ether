package transcode

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/subtitles"
)

const textSubtitleWindow = 12 * time.Second

// Align extraction by title time so neighboring requests can join a read.
// Include preroll for dialogue spanning the leading segment boundary.
func (s *Session) readTextSubtitleWindow(ctx context.Context, input runSpec, lease core.EncoderInputLease, dir string, index int, from, to, duration time.Duration) ([]subtitles.Cue, error) {
	start := from.Truncate(textSubtitleWindow)
	end := (to + textSubtitleWindow - 1).Truncate(textSubtitleWindow)
	if duration > 0 {
		end = min(end, duration)
	}
	seek := max(0, start-textSubtitleWindow)
	key := fmt.Sprintf("hls-text-window\x00%s\x00%d\x00%d", dir, seek, end)

	// Cancel both a running extraction and a request joining another
	// session's extraction when this playback is retired.
	if s.encoder != nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithCancel(ctx)
		stopped := make(chan struct{})
		go func() {
			defer close(stopped)
			select {
			case <-s.encoder.cancel:
				cancel()
			case <-ctx.Done():
			}
		}()
		defer func() {
			cancel()
			<-stopped
		}()
	}

	raw, err := s.m.subtitles.extract(ctx, key, func(ctx context.Context, buf *bytes.Buffer) error {
		work, err := s.encoder.reserve(1)
		if err != nil {
			return err
		}
		defer work[0].finish()

		select {
		case s.m.subtitleSlots() <- struct{}{}:
			defer func() { <-s.m.subtitleSlots() }()
		case <-ctx.Done():
			return ctx.Err()
		}
		input.Input = backgroundReadURL(input.Input)
		input.InputScopeHeaders, err = encoderScopeHeaders(lease, input.Input)
		if err != nil {
			return err
		}

		track := findStream(input.Info, index, "subtitle")
		if input.Info.Container == "mkv" && track != nil && (track.Codec == "subrip" || track.Codec == "srt") {
			cues, err := s.m.probeSubRipWindow(ctx, input, index, seek, end)
			if err == nil {
				buf.WriteByte(1)
				return json.NewEncoder(buf).Encode(cues)
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
		}

		args := []string{"-hide_banner", "-nostdin", "-v", "error", "-xerror", "-copyts", "-start_at_zero"}
		args = append(args, inputSafetyArgs(input.Input, false)...)
		args = append(args, httpInputArgs(input.Input, false)...)
		args = appendInputHeaders(args, input.commandHeaders())
		args = append(args, "-ss", subtitleWindowSeconds(seek), "-t", subtitleWindowSeconds(end-seek),
			"-i", input.Input, "-map", fmt.Sprintf("0:%d", index), "-to", subtitleWindowSeconds(end),
			"-c:s", "ass", "-f", "ass", "-ignore_readorder", "1", "-avoid_negative_ts", "disabled", "pipe:1")
		// A successful window with no cues is still complete and cacheable.
		buf.WriteByte(0)
		var stderr tailWriter
		err = s.m.runSubtitleStream(ctx, args, &boundedImageSubtitle{buf: buf}, &stderr)
		return redactScopedCommandError(err, input)
	})
	if err != nil {
		return nil, err
	}
	if raw[0] == 1 {
		var cues []subtitles.Cue
		err := json.Unmarshal(raw[1:], &cues)
		return cues, err
	}
	// ParseASS reports an error when every cue is empty or a drawing.
	// A clean extractor exit proves coverage even for those windows.
	cues, _ := subtitles.ParseASS(string(raw[1:]))
	return cues, nil
}

// FFprobe checks an interval's end only against selected packets. First
// locate the subtitle packets using every stream as a clock, then read
// just that many subtitle payloads, without searching for a later cue.
func (m *Manager) probeSubRipWindow(ctx context.Context, input runSpec, index int, seek, end time.Duration) ([]subtitles.Cue, error) {
	var origin time.Duration
	if input.Info.FormatStartTime != nil {
		origin = *input.Info.FormatStartTime
	}
	// Read a little beyond the requested end for interleaved/reordered packets.
	const padding = 2 * time.Second
	if origin > time.Duration(1<<63-1)-end-padding {
		return nil, errors.New("subtitle interval overflows")
	}
	var startPoint string
	if seek > 0 && seek+origin > 0 {
		startPoint = subtitleWindowSeconds(seek + origin)
	}
	type packet struct {
		Index    int    `json:"stream_index"`
		PTS      string `json:"pts_time"`
		Duration string `json:"duration_time"`
		Size     int    `json:"size,string"`
		Pos      string `json:"pos"`
		Data     string `json:"data"`
	}
	type result struct {
		Packets []packet
		Streams []struct {
			Index int
			Codec string `json:"codec_name"`
		}
		Format struct {
			Start string `json:"start_time"`
		}
	}
	probe := func(interval string, payload bool) (result, error) {
		args := []string{"-v", "error", "-of", "json=compact=1", "-read_intervals", interval,
			"-probesize", "5000000", "-analyzeduration", "2000000"}
		entries := "packet=stream_index,pts_time,duration_time,size,pos"
		if payload {
			args = append(args, "-select_streams", strconv.Itoa(index), "-show_data")
			entries += ",data"
		}
		args = append(args, "-show_entries", entries+":stream=index,codec_name:format=start_time")
		args = append(args, inputSafetyArgs(input.Input, false)...)
		args = append(args, httpInputArgs(input.Input, false)...)
		args = appendInputHeaders(args, input.commandHeaders())
		args = append(args, "-i", input.Input)

		var data result
		var stdout bytes.Buffer
		var stderr tailWriter
		if err := m.runner.Run(ctx, Command{Path: m.hardware().ffprobe, Args: args, Stdout: &boundedImageSubtitle{buf: &stdout}, Stderr: &stderr}); err != nil {
			return data, err
		}
		if stderr.String() != "" {
			return data, errors.New("subtitle probe reported an input error")
		}
		err := json.Unmarshal(stdout.Bytes(), &data)
		return data, err
	}
	timing, err := probe(startPoint+"%"+subtitleWindowSeconds(end+origin+padding), false)
	if err != nil {
		return nil, err
	}
	found := false
	for _, stream := range timing.Streams {
		found = found || stream.Index == index && stream.Codec == "subrip"
	}
	if !found {
		return nil, errors.New("SubRip stream missing from subtitle probe")
	}
	actualOrigin := parseSignedSeconds(timing.Format.Start)
	if actualOrigin == nil || *actualOrigin != origin {
		if actualOrigin != nil && input.Info.FormatStartTime == nil {
			input.Info.FormatStartTime = actualOrigin
			return m.probeSubRipWindow(ctx, input, index, seek, end)
		}
		return nil, errors.New("subtitle probe clock origin changed")
	}
	var expected []packet
	for _, pkt := range timing.Packets {
		if pkt.Index == index {
			expected = append(expected, pkt)
		}
	}
	if len(expected) == 0 {
		return nil, nil
	}
	payload, err := probe(startPoint+"%+#"+strconv.Itoa(len(expected)), true)
	if err != nil {
		return nil, err
	}
	if payload.Format.Start != timing.Format.Start || len(payload.Packets) != len(expected) ||
		len(payload.Streams) != 1 || payload.Streams[0].Index != index || payload.Streams[0].Codec != "subrip" {
		return nil, errors.New("subtitle probe changed between reads")
	}
	var cues []subtitles.Cue
	for i, packet := range payload.Packets {
		want := expected[i]
		if packet.Index != want.Index || packet.Pos != want.Pos || packet.PTS != want.PTS ||
			packet.Duration != want.Duration || packet.Size != want.Size {
			return nil, errors.New("subtitle packet changed between reads")
		}
		start := parseSignedSeconds(packet.PTS)
		duration := parseSignedSeconds(packet.Duration)
		if start == nil || duration == nil || *duration <= 0 {
			return nil, errors.New("subtitle packet has no usable timing")
		}
		at := *start - origin
		if at >= end || at+*duration <= seek {
			continue
		}
		raw := probeExtradata(packet.Data)
		if len(raw) != packet.Size {
			return nil, errors.New("subtitle packet payload is incomplete")
		}
		body := strings.TrimSpace(subtitles.CleanCueText(strings.ReplaceAll(string(raw), "\r\n", "\n")))
		if body != "" {
			cues = append(cues, subtitles.Cue{Start: at, End: at + *duration, Text: body})
		}
	}
	return cues, nil
}

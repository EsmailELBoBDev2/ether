// Package hlsfixture reads media playlists for diagnostic playback tools.
package hlsfixture

import (
	"fmt"
	"math"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

type Entry struct {
	Sequence            int64
	URI                 *url.URL
	Duration            float64
	Discontinuity       bool
	DiscontinuityNumber int64
	Map                 *url.URL
	Gap                 bool
}

type Playlist struct {
	TargetDuration        float64
	MediaSequence         int64
	DiscontinuitySequence int64
	Entries               []Entry
	Ended                 bool
}

var mapURI = regexp.MustCompile(`(?:^|,)URI="([^"]+)"`)

// Parse resolves media and map URLs against base. On a malformed entry it
// returns the valid prefix and an error identifying the line and sequence.
func Parse(body string, base *url.URL) (Playlist, error) {
	var p Playlist
	header, lines, _ := strings.Cut(strings.TrimSpace(body), "\n")
	if strings.TrimSpace(header) != "#EXTM3U" {
		return p, fmt.Errorf("not an HLS media playlist")
	}
	resolve := func(raw string) (*url.URL, error) {
		ref, err := url.Parse(raw)
		if err != nil {
			return nil, err
		}
		return base.ResolveReference(ref), nil
	}
	var duration float64
	var init *url.URL
	var discCount int64
	var discontinuity, gap bool
	for i, raw := range strings.Split(lines, "\n") {
		line := strings.TrimSpace(raw)
		seq := p.MediaSequence + int64(len(p.Entries))
		tag, value, _ := strings.Cut(line, ":")
		switch {
		case tag == "#EXT-X-TARGETDURATION":
			p.TargetDuration, _ = strconv.ParseFloat(value, 64)
		case tag == "#EXT-X-MEDIA-SEQUENCE":
			p.MediaSequence, _ = strconv.ParseInt(value, 10, 64)
		case tag == "#EXT-X-DISCONTINUITY-SEQUENCE":
			p.DiscontinuitySequence, _ = strconv.ParseInt(value, 10, 64)
		case line == "#EXT-X-DISCONTINUITY":
			discontinuity = true
			discCount++
		case line == "#EXT-X-GAP":
			gap = true
		case line == "#EXT-X-ENDLIST":
			p.Ended = true
		case tag == "#EXT-X-MAP":
			match := mapURI.FindStringSubmatch(value)
			if match == nil {
				return p, fmt.Errorf("line %d: missing map URI", i+2)
			}
			var err error
			init, err = resolve(match[1])
			if err != nil {
				return p, fmt.Errorf("line %d: invalid map URI: %w", i+2, err)
			}
		case tag == "#EXTINF":
			if duration != 0 {
				return p, fmt.Errorf("line %d, segment %d: previous duration has no URI", i+2, seq)
			}
			seconds, _, _ := strings.Cut(value, ",")
			var err error
			duration, err = strconv.ParseFloat(seconds, 64)
			if err != nil || math.IsNaN(duration) || math.IsInf(duration, 0) || duration <= 0 {
				return p, fmt.Errorf("line %d, segment %d: invalid duration %q", i+2, seq, seconds)
			}
		case line != "" && !strings.HasPrefix(line, "#"):
			if duration == 0 {
				return p, fmt.Errorf("line %d, segment %d: missing duration", i+2, seq)
			}
			uri, err := resolve(line)
			if err != nil {
				return p, fmt.Errorf("line %d, segment %d: invalid URI: %w", i+2, seq, err)
			}
			p.Entries = append(p.Entries, Entry{
				Sequence: seq, URI: uri, Duration: duration, Map: init, Gap: gap,
				Discontinuity: discontinuity, DiscontinuityNumber: p.DiscontinuitySequence + discCount,
			})
			duration, discontinuity, gap = 0, false, false
		}
	}
	if duration != 0 {
		return p, fmt.Errorf("segment %d: duration has no URI", p.MediaSequence+int64(len(p.Entries)))
	}
	return p, nil
}

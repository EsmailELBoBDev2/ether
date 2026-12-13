// Package hlstest reads the clear media playlists used by playback diagnostics.
package hlstest

import (
	"fmt"
	"math"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Segment pairs an advertised media URI with its playlist metadata.
type Segment struct {
	Sequence      int
	Duration      time.Duration
	URI           string
	Map           string
	Discontinuity bool
	Gap           bool
}

// Playlist is a snapshot of an HLS media playlist.
type Playlist struct {
	Segments []Segment
	Ended    bool
}

var mapURI = regexp.MustCompile(`(?:^|,)URI="([^"]+)"`)

// ParsePlaylist resolves media and map URIs against the playlist URL.
// It accepts an empty media playlist while an event is starting.
func ParsePlaylist(base *url.URL, body []byte) (Playlist, error) {
	var result Playlist
	header, lines, _ := strings.Cut(string(body), "\n")
	if strings.TrimSpace(header) != "#EXTM3U" {
		return result, fmt.Errorf("invalid HLS playlist")
	}
	var entry Segment
	for _, raw := range strings.Split(lines, "\n") {
		line := strings.TrimSpace(raw)
		switch name, value, _ := strings.Cut(line, ":"); name {
		case "#EXT-X-MEDIA-SEQUENCE":
			n, err := strconv.Atoi(value)
			if err != nil || n < 0 || len(result.Segments) != 0 {
				return result, fmt.Errorf("invalid HLS media sequence")
			}
			entry.Sequence = n
		case "#EXTINF":
			seconds, _, _ := strings.Cut(value, ",")
			n, err := strconv.ParseFloat(seconds, 64)
			if err != nil || math.IsNaN(n) || n <= 0 || n >= float64(math.MaxInt64)/float64(time.Second) {
				return result, fmt.Errorf("invalid HLS segment duration")
			}
			if entry.Duration != 0 {
				return result, fmt.Errorf("missing HLS segment URI")
			}
			entry.Duration = time.Duration(math.Round(n * float64(time.Second)))
		case "#EXT-X-MAP":
			match := mapURI.FindStringSubmatch(value)
			if match == nil {
				return result, fmt.Errorf("missing HLS map URI")
			}
			u, err := resolve(base, match[1])
			if err != nil {
				return result, err
			}
			entry.Map = u
		case "#EXT-X-DISCONTINUITY":
			entry.Discontinuity = true
		case "#EXT-X-GAP":
			entry.Gap = true
		case "#EXT-X-ENDLIST":
			result.Ended = true
		default:
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			if entry.Duration <= 0 {
				return result, fmt.Errorf("missing HLS segment duration")
			}
			u, err := resolve(base, line)
			if err != nil {
				return result, err
			}
			entry.URI = u
			result.Segments = append(result.Segments, entry)
			entry = Segment{Sequence: entry.Sequence + 1, Map: entry.Map}
		}
	}
	if entry.Duration != 0 {
		return result, fmt.Errorf("missing HLS segment URI")
	}
	return result, nil
}

func resolve(base *url.URL, ref string) (string, error) {
	u, err := base.Parse(ref)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.Fragment != "" {
		return "", fmt.Errorf("invalid HLS media URI")
	}
	return u.String(), nil
}

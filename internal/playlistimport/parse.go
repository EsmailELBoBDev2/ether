// Package playlistimport reads playlist files (M3U/M3U8 and CSV) into track
// descriptions a library's kind can identify.
package playlistimport

import (
	"encoding/csv"
	"errors"
	"io"
	"path"
	"regexp"
	"strconv"
	"strings"

	"github.com/braedonsaunders/ether/internal/core"
)

// MaxTracks bounds one import.
const MaxTracks = 500

// ErrUnreadable means the file is not a playlist this package reads.
var ErrUnreadable = errors.New("playlistimport: unreadable playlist")

// Parse reads a playlist file of the given format ("m3u" or "csv") into its
// name (when the file names one) and tracks, at most MaxTracks.
func Parse(format, text string) (string, []core.ImportTrack, error) {
	name, tracks, _, err := ParseWithTruncation(format, text)
	return name, tracks, err
}

// ParseWithTruncation also reports whether the file had more than MaxTracks
// valid entries. It stops after finding the first entry beyond the limit.
func ParseWithTruncation(format, text string) (string, []core.ImportTrack, bool, error) {
	text = strings.TrimPrefix(text, "\uFEFF")
	switch strings.ToLower(format) {
	case "m3u", "m3u8":
		return parseM3U(text)
	case "csv":
		return parseCSV(text)
	}
	return "", nil, false, ErrUnreadable
}

func parseM3U(text string) (string, []core.ImportTrack, bool, error) {
	var (
		name   string
		out    []core.ImportTrack
		extinf *core.ImportTrack
	)
	for raw := range strings.SplitSeq(text, "\n") {
		line := strings.TrimSpace(raw)
		switch {
		case line == "" || line == "#EXTM3U":
		case strings.HasPrefix(line, "#PLAYLIST:"):
			name = strings.TrimSpace(strings.TrimPrefix(line, "#PLAYLIST:"))
		case strings.HasPrefix(line, "#EXTINF:"):
			info := strings.TrimPrefix(line, "#EXTINF:")
			secs, rest := splitExtinf(info)
			if i := strings.IndexByte(secs, ' '); i >= 0 {
				secs = secs[:i] // attributes after the duration
			}
			t := splitArtistTitle(rest)
			t.DurationSec = duration(secs, false)
			extinf = &t
		case strings.HasPrefix(line, "#"):
		default:
			t := core.ImportTrack{}
			if extinf != nil {
				t = *extinf
			} else {
				base := path.Base(strings.ReplaceAll(line, "\\", "/"))
				label := strings.TrimSpace(strings.TrimSuffix(base, path.Ext(base)))
				prefix := trackNumber.FindString(label)
				rest := strings.TrimPrefix(label, prefix)
				if !strings.Contains(prefix, " - ") || strings.Contains(rest, " - ") {
					label = rest
				}
				t = splitArtistTitle(label)
			}
			extinf = nil
			if t.Title != "" {
				if len(out) == MaxTracks {
					return name, out, true, nil
				}
				out = append(out, t)
			}
		}
	}
	if len(out) == 0 {
		return "", nil, false, ErrUnreadable
	}
	return name, out, false, nil
}

// splitExtinf finds the display-name comma outside quoted attributes.
func splitExtinf(info string) (string, string) {
	var quote byte
	for i := range len(info) {
		c := info[i]
		if quote != 0 {
			if c == quote {
				quote = 0
			}
			continue
		}
		switch c {
		case '"':
			quote = c
		case '\'':
			if i > 0 && info[i-1] == '=' {
				quote = c
			}
		case ',':
			return info[:i], info[i+1:]
		}
	}
	return info, ""
}

// splitArtistTitle reads "Artist - Title" without altering the artist label.
func splitArtistTitle(s string) core.ImportTrack {
	s = strings.TrimSpace(s)
	if artist, title, ok := strings.Cut(s, " - "); ok && strings.TrimSpace(artist) != "" {
		return core.ImportTrack{Artist: strings.TrimSpace(artist), Title: strings.TrimSpace(title)}
	}
	return core.ImportTrack{Title: s}
}

// A dot needs whitespace after it. A dash is a track-number separator only
// when an artist and title follow it, or when it isn't the artist separator.
var trackNumber = regexp.MustCompile(`^\d{1,3}(?:\.\s+|\s*-\s+)`)

func parseCSV(text string) (string, []core.ImportTrack, bool, error) {
	r := csv.NewReader(strings.NewReader(text))
	r.FieldsPerRecord = -1
	r.LazyQuotes = true
	header, err := r.Read()
	if err != nil {
		return "", nil, false, ErrUnreadable
	}
	col := map[string]int{}
	artistList := false
	durationColumn := struct {
		index int
		ms    bool
	}{index: -1}
	for i, h := range header {
		key := strings.ToLower(strings.TrimSpace(h))
		switch {
		case key == "title" || key == "track" || key == "track name" || key == "name" || key == "song":
			setOnce(col, "title", i)
		case strings.HasPrefix(key, "artist"):
			if _, exists := col["artist"]; !exists {
				col["artist"] = i
				artistList = key == "artists" || key == "artist name(s)" || key == "artist names"
			}
		case key == "album" || key == "album name":
			setOnce(col, "album", i)
		case key == "isrc":
			setOnce(col, "isrc", i)
		case strings.HasPrefix(key, "duration") || key == "length" || key == "time":
			if durationColumn.index < 0 {
				durationColumn.index = i
				durationColumn.ms = strings.Contains(key, "ms")
			}
		}
	}
	if _, ok := col["title"]; !ok {
		return "", nil, false, ErrUnreadable
	}
	value := func(row []string, i int) string {
		if i < 0 || i >= len(row) {
			return ""
		}
		return strings.TrimSpace(row[i])
	}
	cell := func(row []string, k string) string {
		i, ok := col[k]
		if !ok {
			return ""
		}
		return value(row, i)
	}
	var out []core.ImportTrack
	for {
		row, err := r.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", nil, false, ErrUnreadable
		}
		title := cell(row, "title")
		if title == "" {
			continue
		}
		if len(out) == MaxTracks {
			return "", out, true, nil
		}
		artist := cell(row, "artist")
		if artistList {
			artist = firstArtist(artist)
		}
		t := core.ImportTrack{Title: title, Artist: artist, Album: cell(row, "album"), ISRC: strings.ToUpper(cell(row, "isrc"))}
		t.DurationSec = duration(value(row, durationColumn.index), durationColumn.ms)
		out = append(out, t)
	}
	if len(out) == 0 {
		return "", nil, false, ErrUnreadable
	}
	return "", out, false, nil
}

func setOnce(m map[string]int, k string, i int) {
	if _, ok := m[k]; !ok {
		m[k] = i
	}
}

// firstArtist keeps the main artist of "A, B" or "A; B".
func firstArtist(s string) string {
	for _, sep := range []string{";", ","} {
		if a, _, ok := strings.Cut(s, sep); ok {
			return strings.TrimSpace(a)
		}
	}
	return s
}

// duration reads seconds, milliseconds (ms columns) or m:ss.
func duration(s string, ms bool) float64 {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0
	}
	if m, sec, ok := strings.Cut(s, ":"); ok {
		mi, err1 := strconv.Atoi(m)
		se, err2 := strconv.ParseFloat(sec, 64)
		if err1 == nil && err2 == nil {
			return float64(mi)*60 + se
		}
		return 0
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil || v <= 0 {
		return 0
	}
	if ms {
		return v / 1000
	}
	return v
}

package subtitles

import (
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"strings"
	"time"
)

// ASSDecoder reads a script one line at a time, so streamed and complete
// reads use the same dialogue framing and text conversion.
type ASSDecoder struct {
	Styled bool

	events    bool
	fields    []string
	lastStart time.Duration
	repeats   map[[sha256.Size]byte]int
}

// HasFormat reports whether the script has declared its dialogue fields.
func (d *ASSDecoder) HasFormat() bool {
	return len(d.fields) > 0
}

func (d *ASSDecoder) Line(line string) (Cue, bool) {
	line = strings.TrimSpace(line)
	if strings.HasPrefix(line, "[") {
		d.events = strings.EqualFold(line, "[Events]")
		return Cue{}, false
	}
	name, value, ok := strings.Cut(line, ":")
	if !d.events || !ok {
		return Cue{}, false
	}
	value = strings.TrimSpace(value)
	if strings.EqualFold(name, "Format") {
		fields := strings.Split(strings.ToLower(value), ",")
		var start, end, text bool
		for i := range fields {
			fields[i] = strings.TrimSpace(fields[i])
			start = start || fields[i] == "start"
			end = end || fields[i] == "end"
			text = text || fields[i] == "text"
		}
		d.fields = nil
		if start && end && text {
			d.fields = fields
		}
		return Cue{}, false
	}
	if !strings.EqualFold(name, "Dialogue") || !d.HasFormat() {
		return Cue{}, false
	}
	parts := strings.SplitN(value, ",", len(d.fields))
	if len(parts) != len(d.fields) {
		return Cue{}, false
	}
	var cue Cue
	for i, field := range d.fields {
		switch field {
		case "start":
			cue.Start = assTime(parts[i])
			parts[i] = ""
		case "end":
			cue.End = assTime(parts[i])
			parts[i] = ""
		case "text":
			cue.Text = ASSDialogueText(parts[i], d.Styled)
		}
	}
	if cue.Start < 0 || cue.End <= cue.Start || strings.TrimSpace(cue.Text) == "" {
		return Cue{}, false
	}
	if d.Styled {
		// FFmpeg's ASS script muxer drops packet ReadOrder. Use the raw
		// event fields and the occurrence among identical simultaneous
		// records. The cue's title-clock interval is also part of its key.
		hash := sha256.Sum256([]byte(strings.Join(parts, ",")))
		if cue.Start != d.lastStart {
			clear(d.repeats)
			d.lastStart = cue.Start
		}
		if d.repeats == nil {
			d.repeats = make(map[[sha256.Size]byte]int)
		}
		cue.SourceID = hex.EncodeToString(hash[:]) + ":" + strconv.Itoa(d.repeats[hash])
		d.repeats[hash]++
	}
	return cue, true
}

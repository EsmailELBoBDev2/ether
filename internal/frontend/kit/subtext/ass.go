package subtext

import (
	"errors"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

func recognizesASS(text string) bool {
	for line := range strings.SplitSeq(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, ";") {
			continue
		}
		switch strings.ToLower(line) {
		case "[script info]", "[events]", "[v4 styles]", "[v4+ styles]", "[v4++ styles]":
			return true
		}
		return false
	}
	return false
}

func assEventFields(fields []string) bool {
	// The final Text field may contain commas.
	if len(fields) < 3 || fields[len(fields)-1] != "text" {
		return false
	}
	start, end := 0, 0
	for _, field := range fields {
		switch field {
		case "start":
			start++
		case "end":
			end++
		}
	}
	return start == 1 && end == 1
}

// ParseASS converts Dialogue events using the declared Format field. Styling,
// positioning and karaoke effects are deliberately dropped for text fallbacks.
func ParseASS(text string) ([]Cue, error) {
	var out []Cue
	var fields []string
	events := false
	for _, line := range strings.SplitSeq(normalizeText(text), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "[") {
			events = strings.EqualFold(line, "[Events]")
			fields = nil
			continue
		}
		if !events {
			continue
		}
		name, value, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		value = strings.TrimSpace(value)
		if strings.EqualFold(name, "Format") {
			fields = strings.Split(strings.ToLower(value), ",")
			for i := range fields {
				fields[i] = strings.TrimSpace(fields[i])
			}
			continue
		}
		if !strings.EqualFold(name, "Dialogue") || !assEventFields(fields) {
			continue
		}
		parts := strings.SplitN(value, ",", len(fields))
		if len(parts) != len(fields) {
			continue
		}
		var start, end time.Duration
		body := ""
		for i, f := range fields {
			switch f {
			case "start":
				start = ParseASSTimestamp(parts[i])
			case "end":
				end = ParseASSTimestamp(parts[i])
			case "text":
				body = parts[i]
			}
		}
		body = ASSDialogueText(body, false)
		if start >= 0 && end > start && strings.TrimSpace(body) != "" {
			out = append(out, Cue{Start: start, End: end, Text: body})
		}
	}
	if len(out) == 0 {
		return nil, errors.New("no ASS dialogue cues found")
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Start < out[j].Start })
	return out, nil
}
func ParseASSTimestamp(raw string) time.Duration {
	parts := strings.Split(strings.TrimSpace(raw), ":")
	if len(parts) != 3 {
		return -1
	}
	h, e1 := strconv.ParseInt(parts[0], 10, 64)
	m, e2 := strconv.ParseInt(parts[1], 10, 32)
	sec, e3 := strconv.ParseFloat(parts[2], 64)
	if e1 != nil || e2 != nil || e3 != nil || h < 0 || h > math.MaxInt64/int64(time.Hour) || m < 0 || m > 59 || math.IsNaN(sec) || math.IsInf(sec, 0) || sec < 0 || sec >= 60 {
		return -1
	}
	// Round to whole milliseconds: 2.01 s is 2.009999999 s in float64, which
	// would truncate to a cue one millisecond early.
	return durationAt(h, time.Duration(m)*time.Minute+time.Duration(math.Round(sec*1000))*time.Millisecond)
}

var (
	// assDrawRe finds an ASS drawing mode tag: \p1 and up start drawing,
	// \p0 ends it. \pos and \pbo do not match.
	assDrawRe = regexp.MustCompile(`\\p(\d+)`)
)

var assLineBreaks = strings.NewReplacer(`\N`, "\n", `\n`, "\n", `\h`, " ")

var assBasicStyles = strings.NewReplacer(
	`{\i1}`, "<i>", `{\i0}`, "</i>",
	`{\b1}`, "<b>", `{\b0}`, "</b>",
	`{\u1}`, "<u>", `{\u0}`, "</u>",
)

// ASSDialogueText converts an ASS event's text field to cue text. When
// keepStyles is set, basic bold, italic and underline overrides become markup.
func ASSDialogueText(body string, keepStyles bool) string {
	body = stripASSDrawings(body)
	if keepStyles {
		body = assBasicStyles.Replace(body)
	}
	body = tagRe.ReplaceAllString(body, "")
	return CleanCueText(assLineBreaks.Replace(body))
}

// stripASSDrawings removes the text an ASS line draws in drawing mode
// (typeset sign backgrounds, masks): from an override block with \p1 or
// higher up to one with \p0, the text is vector path commands such as
// "m 0 0 l 100 0", never words. Text before and after a drawing in the same
// line is kept, and override blocks are left for tagRe.
func stripASSDrawings(body string) string {
	if !strings.Contains(body, `\p`) {
		return body
	}
	var out strings.Builder
	drawing := false
	for body != "" {
		open := strings.IndexByte(body, '{')
		if open < 0 {
			if !drawing {
				out.WriteString(body)
			}
			break
		}
		if !drawing {
			out.WriteString(body[:open])
		}
		end := strings.IndexByte(body[open:], '}')
		if end < 0 {
			if !drawing {
				out.WriteString(body[open:])
			}
			break
		}
		block := body[open : open+end+1]
		for _, m := range assDrawRe.FindAllStringSubmatch(block, -1) {
			drawing = strings.TrimLeft(m[1], "0") != ""
		}
		out.WriteString(block)
		body = body[open+end+1:]
	}
	return out.String()
}

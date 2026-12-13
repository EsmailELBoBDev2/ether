package subtitles

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
)

// MovieHash reads exactly the first and last 64 KiB. Call only on cached
// source ranges so hashing does not fetch a release during first-frame startup.
// Implemented from the published OpenSubtitles algorithm, without copied code.
func MovieHash(r io.ReaderAt, size int64) (string, error) {
	if size < 131072 {
		return "", errors.New("moviehash requires at least 128 KiB")
	}
	sum := uint64(size)
	buf := make([]byte, 65536)
	for _, off := range []int64{0, size - 65536} {
		n, err := r.ReadAt(buf, off)
		if n != len(buf) {
			if err == nil {
				err = io.ErrUnexpectedEOF
			}
			return "", err
		}
		for i := 0; i < len(buf); i += 8 {
			sum += binary.LittleEndian.Uint64(buf[i : i+8])
		}
	}
	return fmt.Sprintf("%016x", sum), nil
}

// ParseASS converts Dialogue events using the declared Format field. Styling,
// positioning and karaoke effects are deliberately dropped for text fallbacks.
func ParseASS(text string) ([]Cue, error) {
	var out []Cue
	var fields []string
	events := false
	for _, line := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "[") {
			events = strings.EqualFold(line, "[Events]")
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
		if !strings.EqualFold(name, "Dialogue") || len(fields) == 0 {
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
				start = assTime(parts[i])
			case "end":
				end = assTime(parts[i])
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
func assTime(raw string) time.Duration {
	parts := strings.Split(strings.TrimSpace(raw), ":")
	if len(parts) != 3 {
		return -1
	}
	h, e1 := strconv.ParseInt(parts[0], 10, 32)
	m, e2 := strconv.ParseInt(parts[1], 10, 32)
	sec, e3 := strconv.ParseFloat(parts[2], 64)
	if e1 != nil || e2 != nil || e3 != nil || h < 0 || h > 999 || m < 0 || m > 59 || math.IsNaN(sec) || math.IsInf(sec, 0) || sec < 0 || sec >= 60 {
		return -1
	}
	// Round to whole milliseconds: 2.01 s is 2.009999999 s in float64, which
	// would truncate to a cue one millisecond early.
	return time.Duration(h)*time.Hour + time.Duration(m)*time.Minute + time.Duration(math.Round(sec*1000))*time.Millisecond
}

// Shift applies an offset and playback-rate correction without mutating input.
// Negative cues are dropped or clipped, preserving valid SRT/WebVTT times.
func Shift(cues []Cue, offset time.Duration, rate float64) ([]Cue, error) {
	if math.IsNaN(rate) || math.IsInf(rate, 0) || rate < 0.5 || rate > 2 {
		return nil, errors.New("subtitle rate must be between 0.5 and 2")
	}
	return (Timeline{Offset: offset, Rate: rate}).Cues(cues), nil
}

// Timeline maps source time to presentation time. Use a positive Rate.
type Timeline struct {
	Offset time.Duration
	Rate   float64
}

func (t Timeline) presentation(source time.Duration) time.Duration {
	if t.Rate == 1 {
		return source + t.Offset
	}
	return time.Duration(math.Round(float64(source)*t.Rate)) + t.Offset
}

// SourceRange maps inclusive presentation bounds to source query bounds.
// Round outward so a cue at a sub-tick boundary can still be fetched.
func (t Timeline) SourceRange(from, to time.Duration) (time.Duration, time.Duration, bool) {
	from -= t.Offset
	to -= t.Offset
	if to < 0 {
		return 0, 0, false
	}
	from = max(0, from)
	if t.Rate == 1 {
		return from, to, true
	}
	return time.Duration(math.Floor(float64(from) / t.Rate)),
		time.Duration(math.Ceil(float64(to) / t.Rate)), true
}

// Cues transforms a text track without changing the original. Cues crossing
// zero keep their visible portion. Cues entirely before zero are dropped.
func (t Timeline) Cues(cues []Cue) []Cue {
	var out []Cue
	for _, c := range cues {
		start, end, keep := t.cueBounds(c.Start, c.End)
		if keep {
			c.Start, c.End = start, end
			out = append(out, c)
		}
	}
	return out
}

func (t Timeline) cueBounds(start, end time.Duration) (time.Duration, time.Duration, bool) {
	start = max(0, t.presentation(start))
	end = t.presentation(end)
	return start, end, end > start
}

// SyncHandler serves GET / of cached sidecars and POST /{id} as a
// manual timing adjust written into the correction store.
func (s *Service) SyncHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && strings.Trim(r.URL.Path, "/") == "" {
			items, err := s.CachedSubtitles()
			if err != nil {
				http.Error(w, "Subtitles unavailable", 500)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(items)
			return
		}
		if r.Method == http.MethodPost {
			s.handleManualAdjust(w, r)
			return
		}
		w.Header().Set("Allow", "GET, POST")
		w.WriteHeader(http.StatusMethodNotAllowed)
	})
}

func (s *Service) handleManualAdjust(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimPrefix(strings.Trim(r.URL.Path, "/"), URLPrefix)
	if id == "" || strings.ContainsAny(id, "/\\") {
		http.Error(w, "Not found", http.StatusNotFound)
		return
	}
	if strings.Contains(id, "..") {
		http.Error(w, "Invalid subtitle id", http.StatusBadRequest)
		return
	}
	var body struct {
		OffsetMs  int64   `json:"offsetMs"`
		Rate      float64 `json:"rate"`
		Reference string  `json:"reference"`
		Apply     bool    `json:"apply"`
	}
	if json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&body) != nil {
		http.Error(w, "Invalid request", http.StatusBadRequest)
		return
	}
	if body.OffsetMs < -3600000 || body.OffsetMs > 3600000 {
		http.Error(w, "Offset must be within ±1 hour", http.StatusBadRequest)
		return
	}
	rate := body.Rate
	if rate == 0 {
		rate = 1
	}
	if rate < 0.5 || rate > 2 {
		http.Error(w, "Rate must be between 0.5 and 2", http.StatusBadRequest)
		return
	}
	c := correction{
		Offset: time.Duration(body.OffsetMs) * time.Millisecond,
		Rate:   rate, Applied: body.Apply, Manual: true, Measured: false, Method: "manual",
		Confidence: 1, Inliers: 1, At: s.now().UTC(),
	}
	// Keep deletion from removing this track between reading it and saving its timing.
	s.correctionMu.Lock()
	defer s.correctionMu.Unlock()
	cues, err := s.cuesByCachedID(id)
	if errors.Is(err, core.ErrNotFound) || errors.Is(err, fs.ErrNotExist) {
		writeSubtitleTimingError(w, http.StatusNotFound, "subtitle_not_found", "Subtitles not found.")
		return
	}
	if body.Reference != "" {
		ref, rerr := parseReference(body.Reference)
		if rerr != nil {
			http.Error(w, rerr.Error(), http.StatusBadRequest)
			return
		}
		fit, ok := FitTiming(cues, ref)
		if !ok {
			writeSubtitleTimingError(w, http.StatusUnprocessableEntity, "subtitle_reference_no_match", "Could not match the reference subtitles.")
			return
		}
		c.Offset, c.Rate = fit.Offset, fit.Rate
		c.Confidence, c.Inliers = fit.Confidence, fit.Inliers
	}
	if err != nil || len(cues) == 0 {
		writeSubtitleTimingError(w, http.StatusInternalServerError, "subtitle_timing_read", "Could not read the downloaded subtitles.")
		return
	}
	shifted, err := Shift(cues, c.Offset, c.Rate)
	if err != nil {
		http.Error(w, "Could not adjust subtitle timing.", http.StatusUnprocessableEntity)
		return
	}
	if len(shifted) == 0 {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"warning": "empty"})
		return
	}
	resultID := id
	if c.Applied {
		err = s.saveCorrection(id, manualSource, c, shifted)
	} else {
		resultID, err = s.renderCorrectedCopy(id, shifted)
	}
	if err != nil {
		s.log.Warn("could not save subtitle timing", "id", id, "error", err)
		writeSubtitleTimingError(w, http.StatusInternalServerError, "subtitle_timing_save", "Could not save the subtitle timing.")
		return
	}
	if c.Applied {
		s.log.Info("subtitle alignment applied",
			"id", id,
			"source", manualSource,
			"method", "manual",
			"offset", c.Offset.Round(time.Millisecond),
			"offset_ms", c.Offset.Milliseconds(),
			"scale", math.Round(c.Rate*1e6)/1e6,
		)
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]string{"externalUrl": URLPrefix + resultID})
}

func writeSubtitleTimingError(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"code": code, "error": message})
}

func parseReference(text string) ([]Cue, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil, errors.New("Reference subtitles are empty")
	}
	if looksASS(text) {
		cues, err := ParseASS(text)
		if err != nil || len(cues) == 0 {
			return nil, errors.New("Reference subtitles must be readable ASS, SRT, or WebVTT")
		}
		return cues, nil
	}
	cues, err := ParseCues(text)
	if err != nil || len(cues) == 0 {
		return nil, errors.New("Reference subtitles must be readable ASS, SRT, or WebVTT")
	}
	return cues, nil
}

func looksASS(s string) bool {
	return strings.Contains(s, "[Script Info]") || strings.Contains(s, "[Events]") || strings.Contains(s, "Dialogue:")
}

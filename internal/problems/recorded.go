package problems

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/braedonsaunders/ether/internal/diagnostics"
	"github.com/braedonsaunders/ether/internal/events"
	"github.com/braedonsaunders/ether/internal/extend"
)

// TypeRecorded is a problem the owner captured with Record a problem.
const TypeRecorded = "recorded"

var (
	recordingStarted  = extend.T("You started recording").Source
	recordingFinished = extend.T("You finished recording").Source
)

// Add catalogue keys on read so recordings saved by earlier versions
// translate too, while the persisted text stays readable in support exports.
func localizeRecordedTimeline(entries []TimelineEntry) {
	for i := range entries {
		e := &entries[i]
		switch e.Kind {
		case KindAction:
			if e.Text == recordingStarted || e.Text == recordingFinished {
				e.TextKey = e.Text
			}
		case KindEvent:
			if diagnostics.IsRecordingText(e.Text) {
				e.TextKey = e.Text
			} else if text, suffix, found := strings.Cut(e.Text, " ("); found && diagnostics.IsRecordingText(text) {
				if count, ok := strings.CutSuffix(suffix, " times)"); ok {
					if n, err := strconv.Atoi(count); err == nil && n > 1 {
						e.TextKey, e.Count = text, n
					}
				}
			}
		}
	}
}

// Recorded is one finished recording.
type Recorded struct {
	// CaptureID names the recording; saving it twice returns one problem.
	CaptureID string
	// Category is what the owner picked: playback, picture, subtitles,
	// library or other.
	Category string
	// Note is the owner's own words, kept as data.
	Note     string
	Device   *Ref
	Started  time.Time
	Finished time.Time
	// Steps are what the device and Ether did while recording, oldest first.
	Steps []TimelineEntry
}

// RecordOwner saves a finished recording as an open problem with its
// timeline and the server's log lines from the recording, and returns the
// problem's id. It does not group with other problems and ignores mutes:
// the owner asked for it.
func (s *Service) RecordOwner(ctx context.Context, rec Recorded) (string, error) {
	if s == nil || s.db == nil {
		return "", errors.New("problems unavailable")
	}
	capture := strings.TrimSpace(rec.CaptureID)
	if capture == "" {
		return "", errors.New("recording has no id")
	}
	id := "prb_rec_" + clip(capture, 40)
	if rec.Finished.IsZero() {
		rec.Finished = s.now()
	}
	if rec.Started.IsZero() || rec.Started.After(rec.Finished) {
		rec.Started = rec.Finished
	}
	r := &record{ID: id, Type: TypeRecorded, Severity: Warning, Status: StatusOpen, Occurrences: 1,
		FirstSeen: rec.Started, LastSeen: rec.Finished,
		Subject: Subject{Kind: "device", ID: "recording:" + capture},
		Facts:   map[string]string{"category": rec.Category, "capture": capture},
	}
	if d := rec.Device; d != nil && d.ID != "" {
		r.Subject = Subject{Kind: "device", ID: clip(d.ID, 200), Name: clip(d.Name, 200)}
		addRef(&r.Affected.Devices, &Ref{ID: r.Subject.ID, Name: r.Subject.Name})
	}
	r.Headline = clip(specFor(TypeRecorded).headline(r).english, 300)

	steps := rec.Steps
	if room := MaxTimeline - 2; len(steps) > room {
		steps = steps[len(steps)-room:]
	}
	first := TimelineEntry{At: rec.Started, Kind: KindAction, Text: recordingStarted}
	if note := strings.TrimSpace(rec.Note); note != "" {
		first.Detail = map[string]string{"note": clip(Scrub(note), 500)}
	}
	last := TimelineEntry{At: rec.Finished, Kind: KindAction, Text: recordingFinished}
	if s.opts.Logs != nil {
		last.Logs = s.opts.Logs(rec.Started.Add(-logsBefore), rec.Finished, MaxLogLines, nil)
		for i := range last.Logs {
			last.Logs[i] = scrubLine(last.Logs[i])
		}
	}
	r.LogLines = len(last.Logs)

	s.recordMu.Lock()
	defer s.recordMu.Unlock()
	if _, err := s.get(ctx, s.db, id); err == nil {
		return id, nil
	} else if !errors.Is(err, ErrNotFound) {
		return "", err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	if err := s.insert(ctx, tx, r); err != nil {
		return "", err
	}
	for _, st := range append(append([]TimelineEntry{first}, steps...), last) {
		st.Detail = scrubDetail(st.Detail)
		if _, err := s.addStep(ctx, tx, id, st); err != nil {
			return "", err
		}
	}
	if err := tx.Commit(); err != nil {
		return "", err
	}
	s.refreshBadge(ctx)
	s.changed()
	s.publish(events.EventSystemProblemOpened, r)
	return id, nil
}

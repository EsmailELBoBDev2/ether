package livetv

import (
	"context"
	"errors"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/livetv/dvr"
)

// Event channels supply a timed occurrence, stable fixture ID and explicit
// cancellation. A missing guide row alone never proves cancellation.
func reminderOccurrence(c Channel, id string) (Programme, string, bool) {
	return Programme{}, "", false
}

func (s *Service) followReminders(ctx context.Context, source string) error {
	now := s.o.Now()
	rows, err := s.o.DB.QueryContext(ctx, "SELECT DISTINCT viewer_id FROM livetv_reminders WHERE source_id=? AND expires_ms>?", source, now.UnixMilli())
	if err != nil {
		return err
	}
	var viewers []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		viewers = append(viewers, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, id := range viewers {
		for {
			state, err := readReminders(ctx, s.o.DB, id)
			if err != nil {
				return err
			}
			var remove []string
			var save []reminderMark
			for _, m := range state.marks {
				if m.Source != source || !m.expires().After(now) {
					continue
				}
				c, err := s.DisplayChannel(ctx, m.ChannelID)
				if errors.Is(err, core.ErrNotFound) {
					continue
				}
				if err != nil {
					return err
				}
				if guideSource(c) != source && c.SourceID != source {
					continue
				}
				p, ok, cancel, err := s.followReminder(ctx, c, m, now)
				if err != nil {
					return err
				}
				if cancel {
					remove = append(remove, m.ID)
					continue
				}
				if ok && m.ProgrammeID == p.ID && m.End.Equal(p.End) && !m.Uncertain || !ok && m.Uncertain {
					continue
				}
				m.Uncertain = !ok
				if ok {
					m.Start, m.End, m.ProgrammeID = p.Start.UTC(), p.End.UTC(), p.ID
				}
				save = append(save, m)
			}
			if len(remove)+len(save) == 0 {
				break
			}
			err = state.commit(ctx, s.o.DB, id, remove, save...)
			if errors.Is(err, core.ErrUnauthorized) {
				break
			} // disabled while its marks are retained
			if err == errReminderConflict {
				continue
			}
			if err != nil {
				return err
			}
			s.changedReminders(id)
			break
		}
	}
	return nil
}

func (s *Service) followReminder(ctx context.Context, c Channel, m reminderMark, now time.Time) (dvr.Programme, bool, bool, error) {
	if m.Occurrence != "" {
		p, key, cancel := reminderOccurrence(c, m.Occurrence)
		return dvrProgramme(p, ""), key == m.Occurrence && p.ID != "", cancel, nil
	}
	ps, err := s.programmes(ctx, c, m.Start.Add(-dvr.DriftWindow), m.Start.Add(dvr.DriftWindow+time.Second))
	if err != nil {
		return dvr.Programme{}, false, false, err
	}
	list := make([]dvr.Programme, 0, len(ps))
	for _, p := range ps {
		current := dvrProgramme(p, "")
		if m.sameSlot(current) {
			return current, true, false, nil
		}
		list = append(list, current)
	}
	original := m.Original
	original.ID, original.Start, original.End = m.ProgrammeID, m.Start, m.End
	p, ok := dvr.ReminderAiring(original, list, now, dvrGuide{s: s})
	return p, ok, false, nil
}

func (m reminderMark) sameSlot(p dvr.Programme) bool {
	original := m.Original
	original.ID, original.Start, original.End = m.ProgrammeID, m.Start, m.End
	return p.ID == m.ProgrammeID && p.End.Equal(m.End) && p.Title == original.Title && dvr.EpisodeKey(p) == dvr.EpisodeKey(original)
}

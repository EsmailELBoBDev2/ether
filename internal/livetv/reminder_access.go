package livetv

import (
	"context"
	"github.com/braedonsaunders/ether/internal/core"
	"strings"
)

func (s *Service) newReminder(ctx context.Context, u *core.User, id string) (reminderMark, error) {
	p, c, err := s.guideAiring(ctx, u, id)
	if err != nil {
		return reminderMark{}, err
	}
	if strings.TrimSpace(p.Item.Title) == "" || !p.End.After(p.Start) || p.standIn {
		return reminderMark{}, core.ErrNotFound
	}
	original := dvrProgramme(p, "")
	original.Summary, original.Thumb = "", ""
	return reminderMark{ID: randomID(), ProgrammeID: id, ChannelID: c.ID, Start: p.Start.UTC(), End: p.End.UTC(), Original: original, Key: p.Item.Key, EnforcementRating: p.Item.EnforcementRating}, nil
}

// A replacement may be visible even when the original is now restricted.
// Check both, including for uncertain questions, without disclosing either.
func (s *Service) reminderChannel(ctx context.Context, u *core.User, m reminderMark) (Channel, error) {
	c, err := s.AllowedChannel(ctx, u, m.ChannelID)
	if err != nil {
		return Channel{}, err
	}
	o := m.Original
	original := Programme{ID: o.ID, ChannelID: c.ID, Start: o.Start, End: o.End, Item: Item{Title: o.Title, ShowTitle: o.ShowTitle, Rating: o.Rating, Genres: o.Genres, Key: m.Key, EnforcementRating: m.EnforcementRating}}
	if !s.allowedProgramme(ctx, u, c, &original) {
		return Channel{}, core.ErrNotFound
	}
	p, ok, err := s.programmeAt(ctx, c, m.Start)
	if err != nil {
		return Channel{}, err
	}
	if ok && !s.allowedProgramme(ctx, u, c, &p) {
		return Channel{}, core.ErrNotFound
	}
	return c, nil
}

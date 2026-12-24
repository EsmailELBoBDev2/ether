package livetv

import (
	"context"
	"slices"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
)

const (
	// A title is left out this long before its start at least: later its picture is
	// being opened, and that decides.
	leaveOutAhead = 2 * time.Minute
	// So many of the titles that are left out are looked for again in one round.
	lookAgain = 12
)

// leaveOut takes the titles that are known to have no copy out of the plan of a
// channel whose next programme can start early, before their turn, and puts nothing
// into their place: the next one follows. A title comes back when there is a copy.
func (s *Service) leaveOut(ctx context.Context, c Channel, ps []Programme) error {
	if !s.lengthsReady() {
		return nil
	}
	soon := s.o.Now().Add(leaveOutAhead)
	var gone []Programme
	for _, p := range ps {
		if p.Item.Key != 0 && p.sourceOffset == 0 && p.Start.After(soon) && s.unready(p.Item.Key) &&
			!slices.ContainsFunc(gone, func(g Programme) bool { return g.Item.Key == p.Item.Key && g.readinessViewer == p.readinessViewer }) {
			gone = append(gone, p)
		}
	}
	if c.Personal != nil {
		for _, p := range gone {
			viewer := c
			viewer.personalViewer = &core.User{ID: p.readinessViewer}
			if err := s.movePersonal(ctx, viewer, p, 0); err != nil {
				return err
			}
		}
		return nil
	}
	lengths, titles, now := s.knownChannelLengths(c.ID), c.titles(), s.o.Now()
	away, back := 0, map[core.RatingKey]time.Duration{}
	for key, item := range titles {
		if !lengths.out(key) {
			continue
		}
		if away++; away <= lookAgain { // in another order each time
			s.checkReady(ctx, key)
		}
		if s.isReady(key) {
			facts, err := s.titleFacts(ctx)
			if err != nil {
				return err
			}
			if back[key] = facts[key].length; back[key] == 0 {
				back[key] = time.Duration(item.DurationMS) * time.Millisecond
			}
		}
	}
	changed := false
	if len(back) > 0 {
		if _, err := s.setLengths(ctx, c.ID, lengths.nextGiven(now, zoneOf(c.Timezone)), back); err != nil {
			return err
		}
		changed = true
	}
	out := map[core.RatingKey]time.Duration{}
	for _, p := range gone {
		// With half of the titles gone something else is wrong.
		if _, own := titles[p.Item.Key]; own && !lengths.out(p.Item.Key) && 2*(away+len(out)+1) <= len(titles) {
			out[p.Item.Key] = 0
		}
	}
	if len(out) > 0 {
		if _, err := s.setLengths(ctx, c.ID, gone[0].Start, out); err != nil {
			return err
		}
		s.o.Logger.Info("titles without a copy are left out of a channel's plan", "channel", c.ID, "titles", len(out))
		changed = true
	}
	if changed {
		s.planChanged()
	}
	return nil
}

func (s *Service) unready(key core.RatingKey) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	ready, known := s.readyTitles[key]
	return known && !ready
}

func (s *Service) isReady(key core.RatingKey) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.readyTitles[key]
}

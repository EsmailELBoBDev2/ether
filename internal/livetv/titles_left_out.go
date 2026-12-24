package livetv

import (
	"context"
	"maps"
	"slices"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
)

const (
	// A stand-in isn't on anyway this long before or after.
	standInApart = 6 * time.Hour
	// A title that is left out is searched for once in this time.
	searchAway = 24 * time.Hour
)

// withoutCopies handles the titles that are known to have no copy on a channel
// that plays its list over and over. From the next night on they are left out of
// the plan, and until then another title stands in each one's place, so that no time
// in the guide of today moves.
func (s *Service) withoutCopies(ctx context.Context, c Channel, ps []Programme) error {
	replaced := false
	for _, p := range ps {
		if p.Item.Key == 0 || p.sourceOffset != 0 || !p.Start.After(s.o.Now().Add(programmePrewarm)) || !s.unready(p.Item.Key) {
			continue
		}
		if item, ok := s.standInFor(ctx, c, p); ok {
			sub, _ := joinStandIn(p, item, p.Start)
			sub.standIn = true
			s.latchProgramme(sub)
			replaced = true
		}
	}
	if replaced && s.recorder != nil {
		s.recorder.Replan() // no recording is made of a stand-in
	}
	if !s.lengthsReady() {
		return nil
	}
	return s.leaveOut(ctx, c, ps)
}

// standInFor is the ready title of the channel that fits best into a programme's
// place. It asks nobody.
func (s *Service) standInFor(ctx context.Context, c Channel, p Programme) (best Item, ok bool) {
	place, lengths := p.End.Sub(p.Start), s.knownChannelLengths(c.ID)
	near := map[core.RatingKey]bool{}
	for _, other := range s.readinessSchedule(c, p.Start.Add(-standInApart), p.End.Add(standInApart)) {
		near[other.Item.Key] = true
	}
	cost := time.Duration(-1)
	for _, item := range c.Items {
		if near[item.Key] || lengths.out(item.Key) {
			continue
		}
		over := time.Duration(lengths.at(item, p.Start).DurationMS)*time.Millisecond - place
		misses := -over
		if over > 0 {
			misses = 3 * over // its end would be cut off
		}
		if (cost < 0 || misses < cost) && s.storedCopy(ctx, item.Key) {
			best, cost, ok = item, misses, true
		}
	}
	return best, ok
}

// leaveOut takes titles out of the plan from the next night on, and brings those
// back that have a copy again.
func (s *Service) leaveOut(ctx context.Context, c Channel, ps []Programme) error {
	lengths, titles, now := s.knownChannelLengths(c.ID), c.titles(), s.o.Now()
	change, away := map[core.RatingKey]time.Duration{}, 0
	search := core.RatingKey(0)
	for _, key := range slices.Sorted(maps.Keys(titles)) {
		if !lengths.out(key) {
			continue
		}
		away++
		if !s.storedCopy(ctx, key) {
			if s.searchedAway(key).Add(searchAway).Before(now) && search == 0 {
				search = key
			}
			continue
		}
		facts, err := s.titleFacts(ctx)
		if err != nil {
			return err
		}
		if change[key] = facts[key].length; change[key] == 0 {
			change[key] = time.Duration(titles[key].DurationMS) * time.Millisecond
		}
	}
	for _, p := range ps {
		// With half of the titles gone something else is wrong.
		key := p.Item.Key
		if _, own := titles[key]; own && !lengths.out(key) && s.unready(key) && 2*(away+1) <= len(titles) {
			if _, again := change[key]; !again {
				change[key] = 0
				away++
			}
		}
	}
	if len(change) > 0 {
		if _, err := s.setLengths(ctx, c.ID, lengths.nextGiven(now, zoneOf(c.Timezone)), change); err != nil {
			return err
		}
		s.o.Logger.Info("a channel's titles changed with the copies there are", "channel", c.ID, "titles", len(change), "away", away)
		s.planChanged()
	}
	if search != 0 && s.readinessWatched(c.ID) {
		s.mu.Lock()
		if s.awaySearched == nil {
			s.awaySearched = map[core.RatingKey]time.Time{}
		}
		s.awaySearched[search] = now
		s.mu.Unlock()
		s.checkReady(ctx, search) // the one real search of this round; the next one reads its answer
	}
	return nil
}

func (s *Service) searchedAway(key core.RatingKey) time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.awaySearched[key]
}

// storedCopy reports a title of which a copy is known without asking anybody.
func (s *Service) storedCopy(ctx context.Context, key core.RatingKey) bool {
	if s.o.Availability == nil {
		return false
	}
	known, ready := s.o.Availability.Available(ctx, key)
	return known && ready
}

func (s *Service) unready(key core.RatingKey) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	ready, known := s.readyTitles[key]
	return known && !ready
}

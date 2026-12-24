package livetv

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
)

func filmChannel(id string, films int, listed time.Duration) Channel {
	c := Channel{ID: id, Name: id, Number: "1", Kind: "virtual", Enabled: true}
	for i := range films {
		c.Items = append(c.Items, Item{Key: core.MovieKey(int64(i + 1)), Title: fmt.Sprint("Film ", i+1), DurationMS: listed.Milliseconds()})
	}
	return c
}

// storedPlan is the plan that the stored lengths give now.
func storedPlan(t *testing.T, db *sql.DB, c Channel, from, until time.Time) []Programme {
	t.Helper()
	stored, err := readChannelLengths(t.Context(), db, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	c.lengths = stored[c.ID]
	return Schedule(c, from, until)
}

// A channel gets the lengths of its files at its next boundary, also when a title
// was watched before they were collected. What is learned then waits for a night.
func TestWatchedChannelGetsItsLengthsAtOnce(t *testing.T) {
	now := time.Date(2026, 12, 24, 17, 10, 0, 0, time.UTC)
	length := 55 * time.Minute
	db := store.OpenTest(t)
	const films = 40
	s := testService(t, Options{DB: db, Now: func() time.Time { return now }, FileLengths: func(context.Context, []core.RatingKey, time.Time) (map[core.RatingKey][]time.Duration, []core.RatingKey, error) {
		out := map[core.RatingKey][]time.Duration{}
		for i := range films {
			out[core.MovieKey(int64(i+1))] = []time.Duration{length}
		}
		return out, nil, nil
	}})
	c := filmChannel("films", films, time.Hour)
	if _, err := s.SaveChannel(t.Context(), c); err != nil {
		t.Fatal(err)
	}
	first := storedPlan(t, db, c, now, now.Add(10*time.Hour))
	if err := s.moveAfter(t.Context(), c, first[1], length, false); err != nil {
		t.Fatal(err)
	}
	if err := s.collectLengths(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, p := range storedPlan(t, db, c, now, now.Add(60*time.Hour))[1:] {
		if p.End.Sub(p.Start) != length {
			t.Fatalf("%s at %v still has %v", p.Item.Title, p.Start, p.End.Sub(p.Start))
		}
	}
	// Another version of every file.
	before := storedPlan(t, db, c, now, now.Add(lengthsAhead))
	length = 58 * time.Minute
	if err := s.collectLengths(t.Context()); err != nil {
		t.Fatal(err)
	}
	if after := storedPlan(t, db, c, now, now.Add(lengthsAhead)); !slices.Equal(airingsOf(after), airingsOf(before)) {
		t.Fatal("lengths that were learned later count at once")
	}
	if all := storedPlan(t, db, c, now, now.Add(60*time.Hour)); all[len(all)-2].End.Sub(all[len(all)-2].Start) != length {
		t.Fatal("lengths that were learned later never count")
	}
}

// Two pictures of a channel show copies of different length. The plan ends the
// film with the longer one, on this node and on another, and once that has closed
// with the other.
func TestShorterCopyDoesNotEndTheLongerOne(t *testing.T) {
	now := time.Date(2026, 12, 24, 17, 10, 0, 0, time.UTC)
	const long, short = 120 * time.Minute, 115 * time.Minute
	for _, cluster := range []bool{false, true} {
		t.Run(fmt.Sprint("cluster ", cluster), func(t *testing.T) {
			db := store.OpenTest(t)
			clock := &testClock{now: now}
			node := func() *Service {
				return testService(t, Options{DB: db, Now: clock.Now, Clustered: func() bool { return cluster }})
			}
			s := node()
			c := filmChannel("films", 10, long)
			if _, err := s.SaveChannel(t.Context(), c); err != nil {
				t.Fatal(err)
			}
			film := storedPlan(t, db, c, now, now.Add(12*time.Hour))[1]
			picture := func(s *Service) *scheduleBroadcastPlanner {
				return &scheduleBroadcastPlanner{s: s, channel: c, user: core.User{ID: 1}}
			}
			uhd, hd := picture(s), picture(s)
			if cluster {
				uhd = picture(node())
			}
			closed := uhd.fileOpened(film, film.Start.Add(long))
			uhd.s.programmeOpened(c, film, long, "uhd")
			defer hd.fileOpened(film, film.Start.Add(short))()
			runs := func() time.Duration {
				t.Helper()
				p := storedPlan(t, db, c, clock.Now(), clock.Now().Add(time.Hour))[0]
				if p.ID != film.ID {
					t.Fatalf("%s is on", p.ID)
				}
				return p.End.Sub(p.Start)
			}
			end := func(at time.Time) {
				clock.Set(at)
				hd.mu.Lock()
				hd.tellEndLocked(broadcastPlan{id: "film", airing: film}, film.Start.Add(short), at)
				hd.mu.Unlock()
				time.Sleep(300 * time.Millisecond) // the change goes its own way
			}
			if cluster {
				for length := time.Duration(0); length == 0; time.Sleep(time.Millisecond) {
					var err error
					if length, err = s.openedLength(t.Context(), c.ID, film.Item.Key, film.Start); err != nil {
						t.Fatal(err)
					}
				}
			}
			end(film.Start.Add(short - time.Minute))
			if got := runs(); got != long {
				t.Fatalf("the film ends after %v while a copy of %v is on", got, long)
			}
			closed()
			at := film.Start.Add(short + 30*time.Second)
			end(at)
			if got, want := runs(), short+30*time.Second+nextOpens; !cluster && got != want || cluster && got != long {
				t.Fatalf("with the longer copy closed the film ends after %v", got)
			}
		})
	}
}

// Titles that can't be opened give way to the next one three times in an hour, how
// ever often somebody tunes in anew, and not when a line is down for all channels.
func TestDeadLineDoesNotRunThroughTheList(t *testing.T) {
	now := time.Date(2026, 12, 24, 17, 10, 0, 0, time.UTC)
	clock := &testClock{now: now}
	pb := &eveningPlayback{titles: map[core.RatingKey]eveningTitle{}, programmeSourcePlayback: programmeSourcePlayback{ready: map[core.RatingKey]string{}}}
	for i := range 40 {
		pb.titles[core.MovieKey(int64(i+1))] = eveningTitle{listed: time.Hour, missing: true}
	}
	s := testService(t, Options{Playback: pb, Now: clock.Now})
	skipped := func(c Channel, film int) bool {
		t.Helper()
		p := &scheduleBroadcastPlanner{s: s, channel: c, user: core.User{ID: 1, IsOwner: true}, format: smallBroadcastFormat(), sourceKbps: 3000}
		plan := p.programme(Programme{ID: fmt.Sprint(film), ChannelID: c.ID, Start: clock.Now().Add(-time.Minute), End: clock.Now().Add(time.Hour), Item: c.Items[film]})
		if _, _, err := p.openProgrammeSources(t.Context(), c, plan.airing, plan, nil); err == nil {
			t.Fatal("a film that doesn't exist opened")
		}
		_, card := p.tailPlan(plan.id)
		return card
	}
	one, other := filmChannel("one", 40, time.Hour), filmChannel("other", 40, time.Hour)
	for _, c := range []Channel{one, other} {
		if _, err := s.SaveChannel(t.Context(), c); err != nil {
			t.Fatal(err)
		}
	}
	count := 0
	for film := range 20 { // forty minutes
		if skipped(one, film) {
			count++
		}
		clock.Set(clock.Now().Add(2 * time.Minute))
	}
	if count != mostSkipped {
		t.Fatalf("%d films gave way in forty minutes, want %d", count, mostSkipped)
	}
	clock.Set(clock.Now().Add(2 * time.Hour))
	if !skipped(one, 21) {
		t.Fatal("no film gives way hours later")
	}
	if skipped(other, 21) {
		t.Fatal("a film gave way while another channel couldn't open one either")
	}
}

// The guide puts no other title into the place of one that can't be shown: the
// next one follows it anyway, and would stand there twice. Where the owner chose
// substitutes one of them takes the place.
func TestNoSubstituteInTheGuideWhereTheNextFollows(t *testing.T) {
	for _, substitutes := range []bool{false, true} {
		now := time.Now()
		s := testService(t, Options{})
		c := filmChannel("films", 4, 30*time.Minute)
		if substitutes {
			c.Fallback = c.Items[3:]
		}
		if _, err := s.SaveChannel(t.Context(), c); err != nil {
			t.Fatal(err)
		}
		missing := c.Items[1].Key
		s.mu.Lock()
		s.readyTitles = map[core.RatingKey]bool{}
		for _, item := range c.Items {
			s.readyTitles[item.Key] = item.Key != missing
		}
		s.mu.Unlock()
		plan := Schedule(c, now, now.Add(8*time.Hour))
		s.replaceUnready(c, slices.Clone(plan))
		changed := 0
		for i, p := range s.readyProgrammes(c, slices.Clone(plan)) {
			if p.Item.Key != plan[i].Item.Key {
				changed++
			}
		}
		if (changed > 0) != substitutes {
			t.Errorf("substitutes %t: %d programmes are others in the guide", substitutes, changed)
		}
	}
}

// The whole way with a channel's commercials: with them the listed place stays and
// they fill it, without them the next film follows, and changing that counts from
// the next boundary on.
func TestCommercialsFillWhatTheLengthsLeave(t *testing.T) {
	now := time.Date(2026, 12, 24, 20, 10, 0, 0, time.UTC)
	const listed, real = 30 * time.Minute, 22 * time.Minute
	reel := ReelSnapshot{ID: "ads", Anchor: time.Unix(0, 0).UTC(), Order: "sequence"}
	for i := range 40 {
		reel.Clips = append(reel.Clips, ReelClip{ID: fmt.Sprint("clip", i), Name: "Ad", Duration: 30 * time.Second})
	}
	s := testService(t, Options{Now: func() time.Time { return now }, Graphics: testGraphics{},
		Reels: func(context.Context, string) (ReelSnapshot, error) { return reel, nil },
		FileLengths: func(_ context.Context, keys []core.RatingKey, _ time.Time) (map[core.RatingKey][]time.Duration, []core.RatingKey, error) {
			out := map[core.RatingKey][]time.Duration{}
			for _, key := range keys {
				out[key] = []time.Duration{real}
			}
			return out, nil, nil
		}})
	c := filmChannel("episodes", 7, listed)
	for i := range c.Items {
		c.Items[i].Key = core.EpisodeKey(7, 1, i+1)
	}
	between := &ChannelLook{LookID: "look", Breaks: "between", BreakContent: "reel", ReelID: "ads", BreakSeconds: 60, Placement: "gap"}
	for _, look := range []*ChannelLook{between, nil, between} {
		c.Look = look
		if _, err := s.SaveChannel(t.Context(), c); err != nil {
			t.Fatal(err)
		}
		if err := s.RefreshGuide(t.Context()); err != nil {
			t.Fatal(err)
		}
		if err := s.buildVirtualGuide(t.Context(), false); err != nil {
			t.Fatal(err)
		}
		if err := s.collectLengths(t.Context()); err != nil {
			t.Fatal(err)
		}
		if err := s.RefreshGuide(t.Context()); err != nil {
			t.Fatal(err)
		}
		if err := s.buildVirtualGuide(t.Context(), false); err != nil {
			t.Fatal(err)
		}
		plan := s.virtualProgrammes(c, now, now.Add(20*time.Hour), "playback")
		noHoles(t, plan, now, now.Add(20*time.Hour))
		var films []Programme
		commercials := time.Duration(0)
		for _, p := range plan[1:] {
			if p.Item.Key != 0 {
				films = append(films, p)
			} else if p.Item.ReelClipID != "" {
				commercials += p.End.Sub(p.Start)
			}
		}
		for i, p := range films[1 : len(films)-1] {
			place := films[i+2].Start.Sub(p.Start)
			if p.End.Sub(p.Start) != real || look == nil && place != real || look != nil && (place < listed-30*time.Second || place > listed) {
				t.Fatalf("commercials %t: %s at %v runs %v and has %v", look != nil, p.Item.Title, p.Start, p.End.Sub(p.Start), place)
			}
		}
		if (commercials > time.Hour) != (look != nil) {
			t.Fatalf("commercials %t: %v of them", look != nil, commercials)
		}
	}
}

// Ten of forty films have no copy, and Ether knows it. Over a day none of them
// comes on, no other film stands in their place, there is no hole, and nothing
// that has begun moves. A film that gets a copy comes back. When most have none,
// something else is wrong, and the plan stays.
func TestTitlesWithoutACopyAreLeftOut(t *testing.T) {
	now := time.Date(2026, 12, 24, 17, 10, 0, 0, time.UTC)
	clock := &testClock{now: now}
	var missing knownCopies
	const films = 40
	for i := range films {
		if i%4 == 1 {
			missing.Store(core.MovieKey(int64(i+1)), true)
		}
	}
	s := testService(t, Options{Now: clock.Now, Availability: &missing})
	c := filmChannel("films", films, 50*time.Minute)
	if _, err := s.SaveChannel(t.Context(), c); err != nil {
		t.Fatal(err)
	}
	guide := func() {
		t.Helper()
		if err := s.RefreshGuide(t.Context()); err != nil {
			t.Fatal(err)
		}
		if err := s.buildVirtualGuide(t.Context(), false); err != nil {
			t.Fatal(err)
		}
	}
	round := func() { // what the readiness loop does while somebody watches
		t.Helper()
		guide()
		ps := s.readinessSchedule(c, clock.Now(), clock.Now().Add(3*time.Hour))
		for _, p := range ps {
			s.checkReady(t.Context(), p.Item.Key)
		}
		if err := s.leaveOut(t.Context(), c, ps); err != nil {
			t.Fatal(err)
		}
		guide()
	}
	on := func() Programme {
		t.Helper()
		ps := s.virtualProgrammes(c, clock.Now(), clock.Now().Add(time.Second), "guide")
		if len(ps) != 1 {
			t.Fatalf("%d programmes at %v", len(ps), clock.Now())
		}
		return ps[0]
	}
	day := func() (aired []Programme) {
		t.Helper()
		for end := clock.Now().Add(26 * time.Hour); clock.Now().Before(end); clock.Set(clock.Now().Add(10 * time.Minute)) {
			before := on()
			round()
			if after := on(); after.ID != before.ID || after.Item.Key != before.Item.Key || !after.End.Equal(before.End) {
				t.Fatalf("%s was on and is %s", before.Item.Title, after.Item.Title)
			}
			if len(aired) == 0 || aired[len(aired)-1].ID != before.ID {
				if n := len(aired); n > 0 && !aired[n-1].End.Equal(before.Start) {
					t.Fatalf("a hole of %v before %s", before.Start.Sub(aired[n-1].End), before.Item.Title)
				}
				aired = append(aired, before)
			}
		}
		return aired
	}
	guide()
	seen := map[core.RatingKey]int{}
	for i, p := range day() {
		if _, gone := missing.Load(p.Item.Key); gone && i > 0 {
			t.Errorf("%s has no copy and is on at %v", p.Item.Title, p.Start)
		}
		if seen[p.Item.Key]++; seen[p.Item.Key] > 1 && i < films-10 {
			t.Errorf("%s is on twice", p.Item.Title)
		}
	}
	// One gets a copy.
	found := core.MovieKey(6)
	missing.Delete(found)
	if !slices.ContainsFunc(append(day(), day()...), func(p Programme) bool { return p.Item.Key == found }) {
		t.Error("a film that has a copy again stays away")
	}
	// The provider answers for nothing any more.
	for i := range films {
		missing.Store(core.MovieKey(int64(i+1)), true)
	}
	day()
	left := 0
	for _, item := range c.Items {
		if !s.knownChannelLengths(c.ID).out(item.Key) {
			left++
		}
	}
	if left < films/2 {
		t.Errorf("only %d films are left", left)
	}
}

type knownCopies struct{ sync.Map }

func (k *knownCopies) Available(_ context.Context, key core.RatingKey) (known, ready bool) {
	_, gone := k.Load(key)
	return true, !gone
}

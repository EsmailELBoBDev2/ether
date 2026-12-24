package livetv

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/livetv/dvr"
	"github.com/braedonsaunders/ether/internal/store"
)

func lengthRows(t *testing.T, s *Service, id string) (n int) {
	t.Helper()
	if err := s.o.DB.QueryRowContext(t.Context(), `SELECT COUNT(*) FROM livetv_title_lengths WHERE channel_id=?`, id).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// The owner's files give an existing channel its lengths at its next boundary,
// together, and once. A file that is cut off gives none. Every node lays out the
// same plan, and an app that asks with yesterday's guide gets the programme it
// means.
func TestFilesGiveAChannelItsLengths(t *testing.T) {
	db := store.OpenTest(t)
	now := time.Date(2026, 12, 24, 20, 10, 0, 0, time.UTC)
	clock := &testClock{now: now}
	files := map[core.RatingKey][]time.Duration{}
	var found atomic.Pointer[map[core.RatingKey][]time.Duration]
	found.Store(&map[core.RatingKey][]time.Duration{})
	episode := func(n int) core.RatingKey { return core.EpisodeKey(7, 1, n) }
	node := func() *Service {
		return testService(t, Options{DB: db, Now: clock.Now, FileLengths: func(context.Context, []core.RatingKey) (map[core.RatingKey][]time.Duration, []core.RatingKey, error) {
			return *found.Load(), nil, nil
		}})
	}
	s := node()
	c := Channel{ID: "series", Name: "Series", Number: "1", Kind: "virtual", Enabled: true}
	for n := range 6 {
		c.Items = append(c.Items, Item{Key: episode(n + 1), Title: fmt.Sprint(n + 1), DurationMS: (30 * time.Minute).Milliseconds()})
	}
	if _, err := s.SaveChannel(t.Context(), c); err != nil {
		t.Fatal(err)
	}
	from, until := now.Add(-23*time.Hour), now.Add(7*24*time.Hour)
	guide := func(s *Service) []Programme {
		t.Helper()
		if err := s.RefreshGuide(t.Context()); err != nil {
			t.Fatal(err)
		}
		if err := s.buildVirtualGuide(t.Context(), false); err != nil {
			t.Fatal(err)
		}
		ps := s.virtualProgrammes(c, from, until, "guide")
		noHoles(t, ps, from, until)
		return ps
	}
	collect := func() {
		t.Helper()
		copied := maps.Clone(files)
		found.Store(&copied)
		if err := s.collectLengths(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	// begun checks that nothing moved that had begun by then.
	begun := func(before, after []Programme) {
		t.Helper()
		for i, p := range before {
			if p.Start.After(now) {
				return
			}
			if after[i].ID != p.ID || after[i].Item.Key != p.Item.Key || !after[i].End.Equal(p.End) {
				t.Fatalf("%s until %v is now %s until %v", p.ID, p.End, after[i].ID, after[i].End)
			}
		}
	}
	first := guide(s)
	for n := range 5 {
		files[episode(n+1)] = []time.Duration{time.Duration(22+n) * time.Minute}
	}
	files[episode(6)] = []time.Duration{12 * time.Minute} // cut off
	collect()
	second := guide(s)
	begun(first, second)
	for _, p := range second {
		want := 30 * time.Minute
		if n := p.Item.Key.Episode(); n < 6 && p.Start.After(now) {
			want = time.Duration(21+n) * time.Minute
		}
		if p.End.Sub(p.Start) != want {
			t.Fatalf("episode %d runs %v at %v, want %v", p.Item.Key.Episode(), p.End.Sub(p.Start), p.Start, want)
		}
	}
	if got, want := airingsOf(guide(node())), airingsOf(second); !slices.Equal(got, want) {
		t.Fatal("another node lays out another plan")
	}
	rows := lengthRows(t, s, c.ID)
	collect()
	if n := lengthRows(t, s, c.ID); n != rows {
		t.Fatalf("%d rows after the same files, were %d", n, rows)
	}

	// The guide of an hour ago has other start times.
	i := slices.IndexFunc(first, func(p Programme) bool {
		return p.Start.After(now.Add(3*time.Hour)) && !slices.ContainsFunc(second, func(q Programme) bool { return q.ID == p.ID })
	})
	moved := s.MovedProgrammeID(first[i].ID)
	at := slices.IndexFunc(second, func(p Programme) bool { return p.ID == moved })
	if at < 0 || second[at].Item.Key != first[i].Item.Key {
		t.Fatalf("%s of the old guide is %q now", first[i].ID, moved)
	}
	if id := s.MovedProgrammeID(second[at].ID); id != second[at].ID {
		t.Fatalf("a programme of the guide is called %q", id)
	}

	// What is learned later waits for a night that no app has yet.
	files[episode(6)] = []time.Duration{12 * time.Minute, 12 * time.Minute}
	files[episode(2)] = []time.Duration{26 * time.Minute}
	collect()
	third := guide(s)
	begun(second, third)
	for i, p := range second {
		if p.Start.Before(now.Add(lengthsAhead)) && third[i].ID != p.ID {
			t.Fatalf("%v moved, %v from now", p.Start, p.Start.Sub(now))
		}
	}
	last := third[len(third)-1]
	for _, p := range third[len(third)-20:] {
		if n := p.Item.Key.Episode(); n == 6 && p.End.Sub(p.Start) != 12*time.Minute || n == 2 && p.End.Sub(p.Start) != 26*time.Minute {
			t.Fatalf("episode %d still runs %v at the end of the guide", n, last.End.Sub(last.Start))
		}
	}

	// After years of changes only what the guide still needs is stored.
	for day := range 25 {
		now = now.Add(24 * time.Hour)
		clock.Set(now)
		before := s.virtualProgrammes(c, now.Add(-time.Hour), now, "guide")
		if _, err := s.setLengths(t.Context(), c.ID, now, map[core.RatingKey]time.Duration{episode(day%6 + 1): time.Duration(20+day%9) * time.Minute}); err != nil {
			t.Fatal(err)
		}
		from, until = now.Add(-23*time.Hour), now.Add(7*24*time.Hour)
		after := guide(s)
		if len(before) > 0 && !slices.ContainsFunc(after, func(p Programme) bool { return p.ID == before[0].ID && p.Item.Key == before[0].Item.Key }) {
			t.Fatalf("day %d: %s is gone", day, before[0].ID)
		}
	}
	if n := lengthRows(t, s, c.ID); n > 40 {
		t.Fatalf("%d rows are stored for 6 titles", n)
	}
	if err := s.DeleteChannel(t.Context(), c.ID); err != nil {
		t.Fatal(err)
	}
	if n := lengthRows(t, s, c.ID); n != 0 {
		t.Fatalf("%d rows are left of a deleted channel", n)
	}
}

// A personal channel plans with the real lengths, too, and moves up when a title
// turns out to be shorter or longer.
func TestPersonalChannelHasRealLengths(t *testing.T) {
	now := time.Date(2026, 12, 24, 20, 0, 0, 0, time.UTC)
	s := testService(t, Options{Picker: personalTestPicker{}, Now: func() time.Time { return now }, FileLengths: func(_ context.Context, keys []core.RatingKey) (map[core.RatingKey][]time.Duration, []core.RatingKey, error) {
		return map[core.RatingKey][]time.Duration{keys[0]: {57 * time.Minute}}, nil, nil
	}})
	c := testChannel()
	c.Items, c.Personal = nil, &PersonalRecipe{Ingredients: []PersonalIngredient{{Kind: "picked", Share: 100, Enabled: true}}}
	if _, err := s.SaveChannel(t.Context(), c); err != nil {
		t.Fatal(err)
	}
	alice := &core.User{ID: 1, Title: "Alice"}
	if err := s.buildPersonal(t.Context(), c, alice); err != nil {
		t.Fatal(err)
	}
	c = s.personalChannel(t.Context(), c, alice)
	plan := func() []Programme {
		t.Helper()
		ps, err := s.personalProgrammes(t.Context(), c, alice, now, now.Add(20*time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		noHoles(t, ps, now, now.Add(20*time.Hour))
		return ps
	}
	first := plan()
	if got := first[3].End.Sub(first[3].Start); got != 57*time.Minute {
		t.Fatalf("a film of 57 minutes has %v", got)
	}
	for _, real := range []time.Duration{61 * time.Minute, 40 * time.Minute} {
		if err := s.moveAfter(t.Context(), c, first[1], real, false); err != nil {
			t.Fatal(err)
		}
		moved := plan()
		if moved[0].ID != first[0].ID || moved[1].ID != first[1].ID || moved[1].End.Sub(moved[1].Start) != real || !moved[2].Start.Equal(moved[1].End) {
			t.Fatalf("after %v: %v", real, airingsOf(moved[:3]))
		}
		if got := moved[2].End.Sub(moved[2].Start); got != 57*time.Minute || moved[2].ID != fmt.Sprintf("%s-%d", c.ID, moved[2].Start.UnixMilli()) {
			t.Fatalf("the next one runs %v as %s", got, moved[2].ID)
		}
	}
}

// A planned recording follows its episode when the plan moves, and is planned
// once. One that is running ends at the episode's real end and the margin.
func TestRecordingFollowsItsEpisode(t *testing.T) {
	now := time.Date(2026, 12, 24, 20, 10, 0, 0, time.UTC)
	owner, dir := core.User{ID: 1, IsOwner: true}, t.TempDir()
	s := testService(t, Options{Now: func() time.Time { return now }, DVR: func() DVRSettings { return DVRSettings{Dir: dir} }, InputUser: func(context.Context) (*core.User, error) { return &owner, nil }})
	c := Channel{ID: "series", Name: "Series", Number: "1", Kind: "virtual", Enabled: true}
	lengths := map[core.RatingKey]time.Duration{}
	for n := range 12 {
		key := core.EpisodeKey(7, 1, n+1)
		c.Items = append(c.Items, Item{Key: key, Title: "Hazzard", ShowTitle: "Hazzard", Season: 1, Episode: n + 1, MediaType: "episode", DurationMS: (60 * time.Minute).Milliseconds()})
		lengths[key] = 48 * time.Minute
	}
	if _, err := s.SaveChannel(t.Context(), c); err != nil {
		t.Fatal(err)
	}
	guide := func() []Programme {
		t.Helper()
		if err := s.RefreshGuide(t.Context()); err != nil {
			t.Fatal(err)
		}
		if err := s.buildVirtualGuide(t.Context(), false); err != nil {
			t.Fatal(err)
		}
		return s.virtualProgrammes(c, now, now.Add(12*time.Hour), "guide")
	}
	before := guide()
	margin := 2 * time.Minute
	running, err := s.recorder.store.ScheduleOnce(t.Context(), owner.ID, dvrProgramme(before[0], c.Name), 0, margin, 1)
	if err != nil {
		t.Fatal(err)
	}
	planned, err := s.recorder.store.ScheduleOnce(t.Context(), owner.ID, dvrProgramme(before[5], c.Name), 0, margin, 1)
	if err != nil {
		t.Fatal(err)
	}
	// Days ahead the plan moves by more than an episode's length.
	far := s.virtualProgrammes(c, now.Add(4*24*time.Hour), now.Add(4*24*time.Hour+time.Second), "guide")[0]
	later, err := s.recorder.store.ScheduleOnce(t.Context(), owner.ID, dvrProgramme(far, c.Name), 0, margin, 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.setLengths(t.Context(), c.ID, before[0].Start, lengths); err != nil {
		t.Fatal(err)
	}
	after := guide()
	_, end := running.Window()
	r := &dvrRecorder{d: s.recorder, job: running, end: end}
	if got, want := r.windowEnd(), after[0].End.Add(margin); !got.Equal(want) || !want.Before(end) {
		t.Fatalf("the running recording ends at %v, want %v", got, want)
	}
	var programmes []dvr.Programme
	for _, p := range s.virtualProgrammes(c, now, now.Add(6*24*time.Hour), "guide") {
		programmes = append(programmes, dvrProgramme(p, c.Name))
	}
	s.recorder.planner.Guide = fixedDVRGuide{s, programmes}
	if err := s.recorder.planner.RunViewer(t.Context(), owner.ID); err != nil {
		t.Fatal(err)
	}
	jobs, err := s.recorder.store.Jobs(t.Context(), dvr.JobQuery{UserID: owner.ID, From: now.Add(-time.Hour), Until: now.Add(7 * 24 * time.Hour)})
	if err != nil || len(jobs) != 3 {
		t.Fatalf("%d recordings are planned, want 3 (%v)", len(jobs), err)
	}
	for _, job := range jobs {
		if job.ID == planned.ID && (!job.Programme.Start.Equal(after[5].Start) || !job.Programme.End.Equal(after[5].End) || job.Programme.Episode != before[5].Item.Episode) {
			t.Fatalf("the recording of episode %d is at %v, want %v", before[5].Item.Episode, job.Programme.Start, after[5].Start)
		}
		if job.ID == later.ID {
			on := s.virtualProgrammes(c, job.Programme.Start, job.Programme.Start.Add(time.Second), "guide")
			if len(on) != 1 || on[0].ID != job.Programme.ID || on[0].Item.Episode != far.Item.Episode || !on[0].End.Equal(job.Programme.End) {
				t.Fatalf("the recording of episode %d in four days is at %v, where %v", far.Item.Episode, job.Programme.Start, airingsOf(on))
			}
		}
	}
}

type fixedDVRGuide struct {
	*Service
	programmes []dvr.Programme
}

func (g fixedDVRGuide) DVRGuide(context.Context, int64, time.Time, time.Time) ([]dvr.Programme, error) {
	return g.programmes, nil
}

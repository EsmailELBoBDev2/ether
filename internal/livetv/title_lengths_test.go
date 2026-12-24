package livetv

import (
	"fmt"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
)

func lengthsFrom(rows map[core.RatingKey][]titleLength) *titleLengths {
	return newTitleLengths(rows, "test")
}

// noHoles checks that a plan fills its window without a hole or an overlap.
func noHoles(t *testing.T, ps []Programme, from, until time.Time) {
	t.Helper()
	at := from
	for i, p := range ps {
		if i == 0 && !p.Start.After(from) {
			at = p.Start
		}
		if !p.Start.Equal(at) || !p.End.After(p.Start) {
			t.Fatalf("programme %d (%s%s) runs %v to %v, want it from %v", i, p.Item.Title, p.Item.Slate, p.Start, p.End, at)
		}
		at = p.End
	}
	if at.Before(until) {
		t.Fatalf("the plan ends at %v, want %v", at, until)
	}
}

func episodes(n int, listed time.Duration) []Item {
	var items []Item
	for i := range n {
		items = append(items, Item{Key: core.MovieKey(int64(i + 1)), Title: fmt.Sprint("Episode ", i+1), DurationMS: listed.Milliseconds()})
	}
	return items
}

// A length counts from its moment on. What aired before, and what is on at that
// moment, stays as it was; the next title follows the end of the one before.
func TestLengthsMoveOnlyWhatFollows(t *testing.T) {
	now := time.Date(2026, 12, 24, 20, 10, 0, 0, time.UTC)
	from, until := now.Add(-26*time.Hour), now.Add(8*24*time.Hour)
	for name, c := range map[string]Channel{
		"plain":           {ID: "c", Kind: "virtual", Items: episodes(7, 30*time.Minute)},
		"shuffled":        {ID: "c", Kind: "virtual", Items: episodes(7, 30*time.Minute), Shuffle: true, Seed: 9},
		"a day at a time": {ID: "c", Kind: "virtual", Items: episodes(7, 30*time.Minute), Mode: "random", Seed: 9},
		"with fillers":    {ID: "c", Kind: "virtual", Items: episodes(7, 30*time.Minute), Filler: []Item{{Key: core.MovieKey(50), Title: "Short", DurationMS: 90_000}}},
		"half-hour grid":  {ID: "c", Kind: "virtual", Items: episodes(7, 30*time.Minute), Align: "half", Filler: []Item{{Key: core.MovieKey(50), Title: "Short", DurationMS: 90_000}}},
		"block at 21:00":  {ID: "c", Kind: "virtual", Items: episodes(7, 30*time.Minute), Blocks: []Block{{ID: "b", Start: 21 * 60, End: 23 * 60, Items: episodes(3, 45*time.Minute)}}},
	} {
		t.Run(name, func(t *testing.T) {
			before := Schedule(c, from, until)
			noHoles(t, before, from, until)
			change := now.Add(3 * time.Minute)
			rows := map[core.RatingKey][]titleLength{}
			for i := range 7 {
				rows[core.MovieKey(int64(i+1))] = []titleLength{{change.UnixMilli(), int64(21*60_000 + i*1000)}}
			}
			c.lengths = lengthsFrom(rows)
			after := Schedule(c, from, until)
			noHoles(t, after, from, until)
			changed := false
			for i, p := range after {
				if p.Start.Before(change) {
					if p.ID != before[i].ID || !p.End.Equal(before[i].End) || p.Item.Key != before[i].Item.Key {
						t.Fatalf("%v moved: %s until %v, was %s until %v", p.Start, p.Item.Title, p.End, before[i].Item.Title, before[i].End)
					}
					if !p.End.Before(change) && c.Mode == "" && len(c.Blocks) == 0 && after[i+1].Item.Key != before[i+1].Item.Key {
						t.Fatalf("%s follows, was %s", after[i+1].Item.Title, before[i+1].Item.Title)
					}
				} else if p.Item.Key <= core.MovieKey(7) && p.Item.Slate == "" {
					length := p.End.Sub(p.Start)
					if want := rows[p.Item.Key][0].length; p.Item.DurationMS != want || length.Milliseconds() > want {
						t.Fatalf("%s runs %v at %v, want %dms", p.Item.Title, length, p.Start, want)
					}
					changed = true
				}
			}
			if !changed {
				t.Fatal("no new length counts")
			}
			// Every window shows the same plan.
			for at := from.Add(time.Hour); at.Before(until); at = at.Add(17*time.Hour + 7*time.Minute) {
				got := Schedule(c, at, at.Add(2*time.Hour))
				noHoles(t, got, at, at.Add(2*time.Hour))
				if want := programmeSlice(after, at, at.Add(2*time.Hour)); fmt.Sprint(airingsOf(got)) != fmt.Sprint(airingsOf(want)) {
					t.Fatalf("%v: %v, want %v", at, airingsOf(got), airingsOf(want))
				}
			}
		})
	}
}

func airingsOf(ps []Programme) (out []string) {
	for _, p := range ps {
		out = append(out, fmt.Sprintf("%s=%d until %s", p.ID, p.Item.Key, p.End.Format("15:04:05")))
	}
	return out
}

// Lengths learned one after the other keep what aired between them.
func TestLengthsLearnedOneByOne(t *testing.T) {
	c := Channel{ID: "c", Kind: "virtual", Items: episodes(5, 30*time.Minute)}
	start := time.Date(2026, 12, 24, 0, 0, 0, 0, time.UTC)
	rows := map[core.RatingKey][]titleLength{}
	var aired []string
	at := start
	for range 60 {
		p := Schedule(c, at, at.Add(time.Second))[0]
		rows[p.Item.Key] = append(rows[p.Item.Key], titleLength{p.Start.UnixMilli(), int64(22+len(aired)%5) * 60_000})
		c.lengths = lengthsFrom(rows)
		p = Schedule(c, at, at.Add(time.Second))[0]
		aired = append(aired, airingsOf([]Programme{p})[0])
		at = p.End
	}
	got := airingsOf(Schedule(c, start, at))
	if len(got) != len(aired) {
		t.Fatalf("%d programmes, %d aired", len(got), len(aired))
	}
	for i := range got {
		if got[i] != aired[i] {
			t.Fatalf("programme %d is %s, aired %s", i, got[i], aired[i])
		}
	}
}

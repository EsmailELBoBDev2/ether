package vela

import (
	"testing"
	"testing/synctest"
	"time"
)

func TestDirectStartupRateRequiresBufferingAndFreshMeasurements(t *testing.T) {
	now := time.Unix(1000, 0)
	d := directDeliveryWindow{
		buffering: now.Add(-time.Second),
		clientAt:  now,
		clientBps: 18_900_000,
	}
	if got := d.startupRate(now); got != 0 {
		t.Fatalf("first short stall: got %v, want no early handoff evidence", got)
	}
	d.stalls[1] = now.Add(-5 * time.Second)
	if got := d.startupRate(now); got != d.clientBps {
		t.Fatalf("repeated startup stall: got %v, want %v", got, d.clientBps)
	}
	d.clientAt = now.Add(-time.Minute)
	d.first, d.last, d.bytes, d.samples = now.Add(-4*time.Second), now, 8_000_000, 4
	if got := d.startupRate(now); got != 16_000_000 {
		t.Fatalf("fresh server samples: got %v, want 16000000", got)
	}
	d.buffering = time.Time{}
	if got := d.startupRate(now); got != 0 {
		t.Fatalf("playing: got %v, want no early handoff evidence", got)
	}
}

// An app that gives a stalled session up and opens the film again goes on
// having pauses. They count together, and filling up at a start does not.
func TestStallsCountAcrossSessions(t *testing.T) {
	type step struct {
		after time.Duration
		state string
	}
	pause := []step{{8 * time.Second, "buffering"}, {4 * time.Second, "playing"}}
	begin := []step{{0, "buffering"}, {2 * time.Second, "playing"}}
	for _, tc := range []struct {
		name     string
		title    string // of the second session
		between  time.Duration
		first    []step
		second   []step
		repeated bool // at the end of the second session's last buffering
	}{
		{"four pauses in 64 seconds", "film", 2 * time.Second, append(append(begin, pause...), pause...), append(append(begin, pause...), step{8 * time.Second, "buffering"}), true},
		{"one pause, then one", "film", 2 * time.Second, append(begin, pause...), append(begin, step{8 * time.Second, "buffering"}), false},
		{"opened again and again", "film", time.Second, begin, begin[:1], false},
		{"another film", "other", 2 * time.Second, append(append(begin, pause...), pause...), append(begin, step{8 * time.Second, "buffering"}), false},
		{"another path since", "film", 2 * time.Second, append(append(begin, pause...), pause...), append(begin, step{8 * time.Second, "buffering"}), false},
		{"much later", "film", 3 * time.Minute, append(append(begin, pause...), pause...), append(begin, step{8 * time.Second, "buffering"}), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			i, now := &instance{}, time.Unix(1000, 0)
			play := func(title string, steps []step) *playSession {
				s := &playSession{scope: "family", device: "tv", titleID: title, canHandoff: true, source: 1, seek: 1}
				i.carryStalls(s, now)
				for _, st := range steps {
					now = now.Add(st.after)
					pos := s.position
					if st.state == "buffering" {
						pos += st.after // it played until now
					}
					s.observeDirectDelivery(now, st.state, pos, 0)
					i.noteStalls(s, now)
					s.position = pos
				}
				return s
			}
			play("film", tc.first)
			if tc.name == "another path since" {
				i.forgetStalls(&playSession{scope: "family", device: "tv", titleID: "film"})
			}
			now = now.Add(tc.between)
			s := play(tc.title, tc.second)
			if got := s.directDelivery.repeatedlyStalled(now); got != tc.repeated {
				t.Errorf("repeatedly stalled: %v, want %v (%+v)", got, tc.repeated, s.directDelivery.stalls)
			}
		})
	}
}

// While Ether holds a read of the file back, the plan says so, once however
// many reads wait, and takes it back when the last one is over.
func TestPlanShowsWaitingSource(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		file := object{"id": "primary", "transport": "file", "readiness": "ready"}
		s := &playSession{plan: object{"selectedPathId": "primary", "paths": []object{file}}, signal: make(chan struct{})}
		shown := func(want string, events int) {
			t.Helper()
			synctest.Wait()
			if file["readiness"] != want || len(s.events) != events {
				t.Errorf("readiness %v after %d events, want %s after %d", file["readiness"], len(s.events), want, events)
			}
		}
		s.sourceWaits(true)
		s.sourceWaits(true)
		shown("preparing", 1)
		s.sourceWaits(false)
		shown("preparing", 1)
		s.sourceWaits(false)
		shown("ready", 2)
		file["transport"] = "hls" // its playlist waits by itself
		s.sourceWaits(true)
		shown("ready", 2)
		s.sourceWaits(false)
		shown("ready", 2)
	})
}

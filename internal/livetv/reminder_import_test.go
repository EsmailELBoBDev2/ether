package livetv

import (
	"github.com/braedonsaunders/ether/internal/clusterbus"
	"github.com/braedonsaunders/ether/internal/frontend"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestReminderImport(t *testing.T) {
	var now atomic.Int64
	now.Store(guideTestNow.UnixMilli())
	s, u, p := reminderFixture(t, &now)
	ctx := t.Context()
	refresh := func(offset time.Duration, episode string) {
		at := p.Start.Add(offset)
		guide := xmltvFixture(4, "news=News")
		for _, ts := range []time.Time{p.End, p.Start} {
			guide = strings.ReplaceAll(guide, ts.Format("20060102150405 -0700"), ts.Add(offset).Format("20060102150405 -0700"))
		}
		guide = strings.Replace(guide, at.Format("20060102150405 -0700")+"\" stop=\""+at.Add(time.Hour).Format("20060102150405 -0700")+"\"><title>news show</title>", at.Format("20060102150405 -0700")+"\" stop=\""+at.Add(time.Hour).Format("20060102150405 -0700")+"\"><title>news show</title><episode-num system=\"xmltv_ns\">0."+episode+".</episode-num>", 1)
		if _, err := s.ImportSource(ctx, Source{ID: "src", Name: "IPTV", Playlist: m3uFixture("news=News"), Guide: guide}); err != nil {
			t.Fatal(err)
		}
	}
	refresh(0, "2")
	out, err := s.Reminders(ctx, u, frontend.ReminderRequest{Action: "put", ProgrammeID: p.ID, Mode: "switch", Device: "tv"})
	if err != nil || out.Mark.ID == "" {
		t.Fatal(out, err)
	}
	refresh(time.Minute, "2")
	state, err := readReminders(ctx, s.o.DB, u.ID)
	m := state.marks[out.Mark.ID]
	if err != nil || m.Uncertain || !m.Start.Equal(p.Start.Add(time.Minute)) || m.Revision <= out.Revision {
		t.Fatal(m, err)
	}
	refresh(time.Minute, "3")
	state, err = readReminders(ctx, s.o.DB, u.ID)
	if err != nil || !state.marks[m.ID].Uncertain {
		t.Fatal(state, err)
	}
}
func TestReminderNodes(t *testing.T) {
	var now atomic.Int64
	now.Store(guideTestNow.UnixMilli())
	s, u, p := reminderFixture(t, &now)
	changes := make(chan int64, 4)
	peer := testService(t, Options{DB: s.o.DB, RemindersChanged: func(id int64) { changes <- id }})
	hub := clusterbus.NewHub()
	s.SetBus(hub.Node("one"))
	peer.SetBus(hub.Node("two"))
	defer s.SetBus(nil)
	defer peer.SetBus(nil)
	if _, err := s.Reminders(t.Context(), u, frontend.ReminderRequest{Action: "put", ProgrammeID: p.ID}); err != nil {
		t.Fatal(err)
	}
	if id := <-changes; id != u.ID {
		t.Fatal(id)
	}
	hub.Resync("two")
	if id := <-changes; id != 0 {
		t.Fatal(id)
	}
}

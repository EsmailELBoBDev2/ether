package livetv

import (
	"strings"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/frontend"
)

func TestEventReminderFollowsConfirmedStart(t *testing.T) {
	ctx := t.Context()
	now := time.Date(2026, 12, 29, 13, 0, 0, 0, time.UTC)
	s := testService(t, Options{Now: func() time.Time { return now }})
	u := &core.User{ID: 2}
	if _, err := s.o.DB.Exec("INSERT INTO auth_users(id,username,title,active,created_at,updated_at) VALUES(?,'viewer','Viewer',1,0,0)", 2); err != nil {
		t.Fatal(err)
	}
	refresh := func(name string) {
		t.Helper()
		if _, err := s.ImportSource(ctx, Source{ID: "bay", Name: "Bay", Playlist: m3uFixture("a=PPV 01: "+name, "b=Willow")}); err != nil {
			t.Fatal(err)
		}
	}
	refresh("Otters @ Comets | 29 Dec 13:30")
	cs, err := s.Channels(ctx)
	if err != nil || len(cs) != 2 {
		t.Fatal(err, len(cs))
	}
	draft := tidyDraft{tidyPolicy: tidyPolicy{Schedule: []tidyGroup{{SourceID: "bay", Group: cs[0].Group}}}}
	if _, err := s.tidyChannels(ctx, draft, true); err != nil {
		t.Fatal(err)
	}
	ps, err := s.Guide(ctx, u, now, now.Add(time.Hour))
	if err != nil || len(ps) != 2 {
		t.Fatal(err, ps)
	}
	var id string
	for _, p := range ps {
		if strings.Contains(p.Item.Title, "Otters") {
			id = p.ID
			continue
		}
		if _, err := s.newReminder(ctx, u, p.ID); err == nil {
			t.Fatal("ordinary gap accepted")
		}
	}
	if _, err := s.dvrFindProgramme(ctx, u, id); err == nil {
		t.Fatal("label accepted as recording")
	}
	out, err := s.Reminders(ctx, u, frontend.ReminderRequest{Action: "put", ProgrammeID: id})
	if err != nil || out.Mark.ID == "" {
		t.Fatal(err, out)
	}
	check := func(uncertain bool) {
		t.Helper()
		state, err := readReminders(ctx, s.o.DB, u.ID)
		m := state.marks[out.Mark.ID]
		if err != nil || m.Uncertain != uncertain || m.Occurrence == "" || m.ProgrammeID == id || !m.Start.Equal(now.Add(45*time.Minute)) {
			t.Fatal(err, m)
		}
	}
	refresh("Otters @ Comets | 29 Dec 13:45")
	check(false)
	refresh("Stars @ Oaks | 29 Dec 13:55")
	check(true)
}

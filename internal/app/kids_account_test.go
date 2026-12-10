package app

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/identity"
	"github.com/braedonsaunders/ether/internal/plextv"
	"github.com/braedonsaunders/ether/internal/safety"
)

func TestAdultLibraryDetection(t *testing.T) {
	showTag := func(field, value string) []core.LibraryExclusion {
		return []core.LibraryExclusion{{Action: "show", Match: "all", Rules: []core.CollectionRule{{Field: field, Op: "in", Value: json.RawMessage(`["` + value + `"]`)}}}}
	}
	for _, tc := range []struct {
		name string
		lib  core.Library
		want string
	}{
		{"ThePornDB plugin library", core.Library{Name: "Grown-ups", Source: core.LibraryPlugin, PluginID: "community.theporndb.adult", KindKey: "adult"}, "plugin"},
		{"named Adult", core.Library{Name: "Adult", Source: core.LibraryCatalog}, "name"},
		{"named XXX", core.Library{Name: "XXX picks", Source: core.LibraryCatalog}, "name"},
		{"named 18+", core.Library{Name: "Films 18+", Source: core.LibraryCatalog}, "name"},
		{"young adult is not adult", core.Library{Name: "Young Adult", Source: core.LibraryCatalog}, ""},
		{"NC-17 only", core.Library{Name: "Late night", Source: core.LibraryCatalog, Rules: showTag("contentRating", "NC-17")}, "rules"},
		{"nsfw tag", core.Library{Name: "Late night", Source: core.LibraryCatalog, Rules: showTag(core.RuleFieldTag, "nsfw")}, "rules"},
		{"kids tag", core.Library{Name: "Kids Movies", Source: core.LibraryCatalog, Rules: showTag(core.RuleFieldTag, "kids")}, ""},
		{"plain movies", core.Library{Name: "Movies", Source: core.LibraryCatalog}, ""},
	} {
		if got := detectAdult(tc.lib); got != tc.want {
			t.Errorf("%s: detectAdult = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestKidsStatusIsDerivedFromAllFourSettings(t *testing.T) {
	adult := []adultLibrary{{ID: 1, Name: "Movies"}, {ID: 9, Name: "Adult", Adult: true}}
	kids := []kidsLibraryRef{{ID: 20, MediaType: core.TypeMovie}, {ID: 21, MediaType: core.TypeShow}}
	full := core.User{ID: 5, MaxContentRating: "TV-Y", AllowedLibraries: []core.LibraryID{1, 20, 21}}
	p := safety.Policy{AllowedTags: []string{"Kids"}, DailyMinutesSchoolDay: 45}
	if got := evaluateKids(&full, p, adult, kids); got.State != kidsStateKids {
		t.Fatalf("all four = %+v, want a kids account", got)
	}
	for name, edit := range map[string]func(*core.User, *safety.Policy){
		"rating R":             func(u *core.User, _ *safety.Policy) { u.MaxContentRating = "R" },
		"no rating":            func(u *core.User, _ *safety.Policy) { u.MaxContentRating = "" },
		"adult library opened": func(u *core.User, _ *safety.Policy) { u.AllowedLibraries = append(u.AllowedLibraries, 9) },
		"every library opened": func(u *core.User, _ *safety.Policy) { u.AllowedLibraries = nil },
		"kids tag removed":     func(_ *core.User, p *safety.Policy) { p.AllowedTags = nil },
		"kids library removed": func(u *core.User, _ *safety.Policy) { u.AllowedLibraries = []core.LibraryID{1, 20} },
		"owner is never a kid": func(u *core.User, _ *safety.Policy) { u.IsOwner = true },
	} {
		u, pol := full, p
		u.AllowedLibraries = slices.Clone(full.AllowedLibraries)
		edit(&u, &pol)
		if got := evaluateKids(&u, pol, adult, kids); got.State != kidsStateOff {
			t.Errorf("%s: state %q, want a normal account", name, got.State)
		}
	}
	// Any age group's rating limit is a kids rating.
	for _, rating := range []string{"G", "TV-Y7", "PG", "TV-14", "PG-13"} {
		u := full
		u.MaxContentRating = rating
		if got := evaluateKids(&u, p, adult, kids); got.State != kidsStateKids {
			t.Errorf("rating %s = %q, want kids", rating, got.State)
		}
	}
	// Time limits never decide the status.
	off := p
	off.DailyMinutesSchoolDay, off.EpisodesInARow = 0, 0
	if got := evaluateKids(&full, off, adult, kids); got.State != kidsStateKids {
		t.Fatalf("without time limits = %q, want kids", got.State)
	}
	// Without Kids libraries there is no kids account.
	if got := evaluateKids(&full, p, adult, nil); got.State != kidsStateOff {
		t.Fatalf("no Kids libraries = %q, want normal", got.State)
	}
}

func TestKidsAccountApplyShareAndUndo(t *testing.T) {
	a := setupTestApp(t, true)
	ctx := context.Background()
	if err := a.users.SetOwner(ctx, plextv.Account{ID: 42, Username: "owner"}, "owner-token"); err != nil {
		t.Fatal(err)
	}
	adultLib, err := a.libraries.Create(ctx, "Adult", core.TypeMovie, nil, "show", core.Presentations{})
	if err != nil {
		t.Fatal(err)
	}
	local, err := identity.NewLocal(a.db)
	if err != nil {
		t.Fatal(err)
	}
	first, err := local.CreateViewer(ctx, "kidone", "password-1234")
	if err != nil {
		t.Fatal(err)
	}
	second, err := local.CreateViewer(ctx, "kidtwo", "password-1234")
	if err != nil {
		t.Fatal(err)
	}
	if err := a.users.RefreshViewers(ctx); err != nil {
		t.Fatal(err)
	}
	// A viewer who had a time limit keeps it.
	if err := a.safety.Put(ctx, second, safety.Policy{DailyMinutesSchoolDay: 30}); err != nil {
		t.Fatal(err)
	}
	status := func(id int64) kidsStatus {
		t.Helper()
		_, _, st, err := a.kidsStatusOf(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return st
	}
	before := status(first)
	if before.State != kidsStateOff || !slices.ContainsFunc(before.AdultLibraries, func(l adultLibrary) bool { return l.ID == adultLib.ID && l.Adult && l.Reason == "name" }) {
		t.Fatalf("before = %+v, want a normal account and Adult detected", before)
	}

	changes, err := a.applyKids(ctx, first, "")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"rating", "tag", "dailyLimit", "episodesInARow"}
	if len(before.AdultAccess) > 0 {
		want = append(want, "adult")
	}
	for _, w := range want {
		if !slices.Contains(changes, w) {
			t.Fatalf("changes = %v, missing %s", changes, w)
		}
	}
	st := status(first)
	if st.State != kidsStateKids || len(st.KidsLibraries) != 2 {
		t.Fatalf("after = %+v, want a kids account with Kids Movies and Kids TV", st)
	}
	u, _ := a.users.User(ctx, first)
	if u.MaxContentRating != "PG" || slices.Contains(u.AllowedLibraries, adultLib.ID) {
		t.Fatalf("user = rating %q libraries %v", u.MaxContentRating, u.AllowedLibraries)
	}
	p := a.safety.Get(first)
	// The default age group (6 to 12) fills in the whole Kids section.
	if !slices.Contains(p.AllowedTags, "kids") || p.DailyMinutesSchoolDay != 120 || p.DailyMinutesWeekend != 180 || p.EpisodesInARow != 3 ||
		p.PausedStopMinutes != 15 || p.KidsAge != "family" || p.Bedtime == nil || p.Bedtime.Time != "20:30" || p.Bedtime.WeekendTime != "21:30" ||
		!p.StopAtBedtime || len(p.LimitWarnings) != 3 || p.BedtimeStopMessage != "BEDTIME" || p.LimitStopMessage != "Screen time is over for today" {
		t.Fatalf("policy = %+v bedtime %+v", p, p.Bedtime)
	}
	if st.Age != "family" {
		t.Fatalf("age = %q", st.Age)
	}

	// The Kids libraries are made once, shared, and found again when renamed.
	libsBefore, _ := a.libraries.List(ctx)
	if err := a.libraries.Rename(ctx, st.KidsLibraries[0].ID, "Little ones"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.applyKids(ctx, second, ""); err != nil {
		t.Fatal(err)
	}
	libsAfter, _ := a.libraries.List(ctx)
	if len(libsAfter) != len(libsBefore) {
		t.Fatalf("libraries %d -> %d, want the Kids libraries shared", len(libsBefore), len(libsAfter))
	}
	if st2 := status(second); st2.State != kidsStateKids || st2.KidsLibraries[0].ID != st.KidsLibraries[0].ID || st2.KidsLibraries[0].Name != "Little ones" {
		t.Fatalf("second = %+v", st2)
	}
	if p2 := a.safety.Get(second); p2.DailyMinutesSchoolDay != 30 || p2.DailyMinutesWeekend != 180 || p2.EpisodesInARow != 3 {
		t.Fatalf("second policy = %+v, want the owner's own daily limit kept and the rest filled", p2)
	}

	// Another age group moves only values still at the old group's defaults.
	p2 := a.safety.Get(second)
	p2.EpisodesInARow = 5
	if err := a.safety.Put(ctx, second, p2); err != nil {
		t.Fatal(err)
	}
	if _, err := a.applyKids(ctx, second, "preschool"); err != nil {
		t.Fatal(err)
	}
	u2, _ := a.users.User(ctx, second)
	p2 = a.safety.Get(second)
	if u2.MaxContentRating != "G" || p2.KidsAge != "preschool" || p2.DailyMinutesSchoolDay != 30 || p2.DailyMinutesWeekend != 90 || p2.EpisodesInARow != 5 || p2.Bedtime.Time != "19:30" {
		t.Fatalf("preschool = rating %q policy %+v", u2.MaxContentRating, p2)
	}
	if status(second).State != kidsStateKids {
		t.Fatal("changing the age group lost the kids account")
	}

	// A hand edit of one condition makes a normal account and keeps the rest.
	edited := *u
	edited.MaxContentRating = "R"
	if err := a.users.UpdateUser(ctx, edited); err != nil {
		t.Fatal(err)
	}
	if st := status(first); st.State != kidsStateOff {
		t.Fatalf("after editing the rating = %q, want normal", st.State)
	}
	if p := a.safety.Get(first); !slices.Contains(p.AllowedTags, "kids") || p.EpisodesInARow != 3 {
		t.Fatalf("hand edit changed the policy: %+v", p)
	}

	// Switching off and keeping the other settings removes only the tag.
	if _, err := a.applyKids(ctx, first, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := a.undoKids(ctx, first, false); err != nil {
		t.Fatal(err)
	}
	u, _ = a.users.User(ctx, first)
	p = a.safety.Get(first)
	if status(first).State != kidsStateOff || u.MaxContentRating != "PG" || slices.Contains(p.AllowedTags, "kids") || p.EpisodesInARow != 3 {
		t.Fatalf("keep = rating %q policy %+v", u.MaxContentRating, p)
	}

	// Undo takes back the switch's settings but never reopens Adult.
	if _, err := a.applyKids(ctx, first, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := a.undoKids(ctx, first, true); err != nil {
		t.Fatal(err)
	}
	u, _ = a.users.User(ctx, first)
	p = a.safety.Get(first)
	if u.MaxContentRating != "" || p.DailyMinutesSchoolDay != 0 || p.EpisodesInARow != 0 || p.Bedtime != nil || p.PausedStopMinutes != 0 || p.KidsAge != "" || slices.Contains(p.AllowedTags, "kids") {
		t.Fatalf("undo = rating %q policy %+v", u.MaxContentRating, p)
	}
	if len(u.AllowedLibraries) == 0 || slices.Contains(u.AllowedLibraries, adultLib.ID) || slices.Contains(u.AllowedLibraries, st.KidsLibraries[0].ID) {
		t.Fatalf("undo libraries = %v, want the others without Adult or Kids", u.AllowedLibraries)
	}

	// The owner has no kids account.
	owner, err := a.users.Owner(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.applyKids(ctx, owner.ID, ""); !errors.Is(err, errKidsOwner) {
		t.Fatalf("owner apply = %v", err)
	}
}

func TestKidsAccountConsoleAPI(t *testing.T) {
	a := setupTestAppOwner(t)
	ctx := context.Background()
	local, err := identity.NewLocal(a.db)
	if err != nil {
		t.Fatal(err)
	}
	id, err := local.CreateViewer(ctx, "kidapi", "password-1234")
	if err != nil {
		t.Fatal(err)
	}
	if err := a.users.RefreshViewers(ctx); err != nil {
		t.Fatal(err)
	}
	call := func(method, path, body string) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, "http://localhost/ether/api"+path, strings.NewReader(body))
		r.RemoteAddr = "127.0.0.1:1000"
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Plex-Token", "test-owner")
		r.Header.Set("X-Ether-Request", "1")
		w := httptest.NewRecorder()
		a.handler.ServeHTTP(w, r)
		return w
	}
	viewer := strconv.FormatInt(id, 10)
	if w := call(http.MethodPost, "/safety/viewers/"+viewer+"/kids", `{"enabled":true}`); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"state":"kids"`) {
		t.Fatalf("kids on: %d %s", w.Code, w.Body)
	}
	w := call(http.MethodGet, "/safety/viewers/status", "")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"`+viewer+`":"kids"`) {
		t.Fatalf("status: %d %s", w.Code, w.Body)
	}
	w = call(http.MethodGet, "/safety/viewers/"+viewer, "")
	var detail viewerSafetyDetail
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &detail) != nil || detail.Watch == nil || !detail.Watch.Limited || detail.Watch.EpisodesInARow != 3 {
		t.Fatalf("detail: %d %s", w.Code, w.Body)
	}
	w = call(http.MethodPost, "/safety/viewers/"+viewer+"/bonus", `{"minutes":30}`)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"bonusMinutes":30`) {
		t.Fatalf("bonus: %d %s", w.Code, w.Body)
	}
	if w = call(http.MethodPost, "/safety/viewers/"+viewer+"/bonus", `{"minutes":0}`); w.Code != http.StatusBadRequest {
		t.Fatalf("zero bonus: %d", w.Code)
	}
	if w = call(http.MethodPost, "/safety/viewers/"+viewer+"/kids", `{"enabled":true,"age":"teens"}`); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"age":"teens"`) || !strings.Contains(w.Body.String(), `"episodesInARow":4`) {
		t.Fatalf("teens: %d %s", w.Code, w.Body)
	}
	if w = call(http.MethodPost, "/safety/viewers/"+viewer+"/kids", `{"enabled":true,"age":"toddlers"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("unknown age group: %d", w.Code)
	}
	if w = call(http.MethodPost, "/safety/viewers/"+viewer+"/kids", `{"enabled":false,"undo":true}`); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"state":"off"`) {
		t.Fatalf("kids off: %d %s", w.Code, w.Body)
	}
	// Messages: nothing playing is not an error; the text is bounded.
	if w = call(http.MethodPost, "/safety/viewers/"+viewer+"/message", `{"message":"Dinner is ready"}`); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"streams":0`) {
		t.Fatalf("viewer message: %d %s", w.Code, w.Body)
	}
	if w = call(http.MethodPost, "/safety/viewers/"+viewer+"/message", `{"message":"`+strings.Repeat("a", 4097)+`"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("long message: %d", w.Code)
	}
	if w = call(http.MethodPost, "/stats/sessions/missing/message", `{"message":"hi"}`); w.Code != http.StatusNotFound {
		t.Fatalf("stream message to a missing stream: %d %s", w.Code, w.Body)
	}
	if w = call(http.MethodPost, "/stats/sessions/missing/message", `{"message":"  "}`); w.Code != http.StatusBadRequest {
		t.Fatalf("empty stream message: %d %s", w.Code, w.Body)
	}
}

func TestKidsSwitchTakesTheOwnersTimeZone(t *testing.T) {
	a := setupTestApp(t, true)
	ctx := context.Background()
	local, err := identity.NewLocal(a.db)
	if err != nil {
		t.Fatal(err)
	}
	kid, err := local.CreateViewer(ctx, "zonekid", "password-1234")
	if err != nil {
		t.Fatal(err)
	}
	if err := a.users.RefreshViewers(ctx); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	// A zone the server is already in at that moment changes nothing.
	_, offset := now.In(time.Local).Zone()
	same := "Etc/GMT"
	if offset != 0 {
		same = time.Local.String()
	}
	if zoned, err := a.prefillKidsTimezone(ctx, kid, same, now); err != nil || zoned {
		t.Fatalf("server's own zone: zoned=%v err=%v", zoned, err)
	}
	far := "Pacific/Kiritimati" // UTC+14: never the server's offset
	if zoned, err := a.prefillKidsTimezone(ctx, kid, "Not/AZone", now); err != nil || zoned {
		t.Fatalf("unknown zone: zoned=%v err=%v", zoned, err)
	}
	if zoned, err := a.prefillKidsTimezone(ctx, kid, far, now); err != nil || !zoned {
		t.Fatalf("owner's zone: zoned=%v err=%v", zoned, err)
	}
	if got := a.safety.Get(kid).Timezone; got != far {
		t.Fatalf("timezone = %q, want %q", got, far)
	}
	// A zone the viewer already has is never replaced.
	if zoned, _ := a.prefillKidsTimezone(ctx, kid, "Africa/Cairo", now); zoned || a.safety.Get(kid).Timezone != far {
		t.Fatalf("existing zone replaced: %q", a.safety.Get(kid).Timezone)
	}
}

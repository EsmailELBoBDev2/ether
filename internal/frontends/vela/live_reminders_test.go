package vela

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/braedonsaunders/ether/internal/frontend"
	"github.com/braedonsaunders/ether/internal/frontend/frontendtest"
)

type reminderFake struct {
	liveRecorderFake
	q     frontend.ReminderRequest
	calls int
}

func (f *reminderFake) LiveReminders(_ context.Context, v *frontend.Viewer, q frontend.ReminderRequest) (frontend.ReminderResult, error) {
	f.q = q
	f.calls++
	out := frontend.ReminderResult{Revision: 1}
	if q.Action == "answer" {
		out.Code = "reminder_stale"
	}
	return out, nil
}
func TestReminderRoutes(t *testing.T) {
	f := &reminderFake{}
	i := &instance{mux: http.NewServeMux(), host: frontend.Host{Identity: identityFake{}, Experience: frontendtest.Experience{}, LiveTV: f}}
	i.routes()
	call := func(method, path, body string, status int, part string) {
		t.Helper()
		r := httptest.NewRequest(method, "/vela/v0/live/reminders"+path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer token")
		r.Header.Set("X-Vela-Device-Id", "tv")
		r.Header.Set("X-Vela-Language", "fr")
		w := httptest.NewRecorder()
		i.Handler().ServeHTTP(w, r)
		if w.Code != status || !strings.Contains(w.Body.String(), part) {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	call("GET", "?from=2026-12-30T12:00:00Z&until=2026-12-30T14:00:00Z", "", 200, `"programmeIds":[]`)
	call("PATCH", "", `{"leadMinutes":3}`, 400, "invalid_request")
	call("PATCH", "", `{"leadMinutes":2}`, 200, "preferences")
	if f.q.LeadMinutes != 2 {
		t.Fatal(f.q)
	}
	call("PUT", "/p", "", 200, "mark")
	call("PUT", "/p", `{"mode":"switch","device":"other"}`, 200, "mark")
	if f.q.Device != "tv" || f.q.Mode != "switch" || f.q.ProgrammeID != "p" {
		t.Fatal(f.q)
	}
	call("DELETE", "/p", "", 200, "programmeId")
	call("POST", "/m/answer", `{"answer":"watch","revision":1}`, 409, `"items":[]`)
	call("POST", "/m/answer", `{"answer":"watch","revision":1}`, 409, "reminder_stale")
	if f.calls != 7 {
		t.Fatal(f.calls)
	}
}

func TestReminderWords(t *testing.T) {
	for _, code := range []string{"reminder_unavailable", "reminder_stale", "reminder_started", "reminder_limit", "invalid_request", "programme"} {
		for locale, text := range reminderMessages[code] {
			if strings.TrimSpace(text) == "" {
				t.Errorf("%s missing locale %d", code, locale)
			}
		}
	}
	if got := reminderMessages["reminder_started"][0]; got != "This programme has already started." {
		t.Fatal(got)
	}
	item := frontend.ReminderItem{Uncertain: true, Title: "replacement"}
	snap := reminderSnapshot(frontend.ReminderResult{Items: []frontend.ReminderItem{item}}, 3)
	if got := snap["items"].([]frontend.ReminderItem)[0].Title; got != "Votre programme" {
		t.Fatal(got)
	}
}

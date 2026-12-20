package problems

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// startAfter leaves the marker of an earlier run behind, starts Ether on a
// host whose current boot is boot, and returns what that start reported and
// logged.
func startAfter(t *testing.T, version, boot string, previous runMarker) ([]Problem, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "problems.running")
	var logs bytes.Buffer
	s, c := newTestService(t, Options{
		RunMarker: path, Version: version,
		BootID: func(context.Context) string { return boot },
		Logger: slog.New(slog.NewTextHandler(&logs, nil)),
	})
	previous.Started = c.t.Add(-time.Hour)
	if !previous.Stopping.IsZero() {
		previous.Stopping = c.t.Add(-10 * time.Second)
	}
	data, err := json.Marshal(previous)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	s.startRunMarker(t.Context())
	page, err := s.List(t.Context(), Query{})
	if err != nil {
		t.Fatal(err)
	}
	var found []Problem
	for _, item := range page.Items {
		p, err := s.Get(t.Context(), item.ID)
		if err != nil {
			t.Fatal(err)
		}
		found = append(found, *p)
	}
	return found, logs.String()
}

func TestUncleanStopIsOnlyACrashWithoutAStopRequest(t *testing.T) {
	const thisBoot = "this-boot"
	asked := time.Unix(1, 0)
	for name, tc := range map[string]struct {
		boot          string
		previous      runMarker
		typ, severity string
		headline      string
		summary       string
	}{
		"killed while running":                       {thisBoot, runMarker{Boot: thisBoot, Version: "1.0.0"}, TypeServerCrashed, Critical, "Ether stopped unexpectedly", ""},
		"killed while running, then updated":         {thisBoot, runMarker{Boot: thisBoot, Version: "0.9.0"}, TypeServerCrashed, Critical, "Ether stopped unexpectedly", ""},
		"marker from before stop requests were kept": {thisBoot, runMarker{Boot: thisBoot}, TypeServerCrashed, Critical, "Ether stopped unexpectedly", ""},
		"host went down while running":               {thisBoot, runMarker{Boot: "another-boot", Version: "1.0.0"}, TypeHostRestarted, Warning, "The computer Ether runs on restarted unexpectedly", ""},
		"stop cut short":                             {thisBoot, runMarker{Boot: thisBoot, Version: "1.0.0", Stopping: asked}, TypeForcedStop, Info, "Ether was stopped before it finished closing", "It didn't crash"},
		"stop cut short by an update":                {thisBoot, runMarker{Boot: thisBoot, Version: "0.9.0", Stopping: asked}, TypeForcedStop, Info, "Ether was stopped before it finished closing for an update", "0.9.0 to 1.0.0"},
		"stop cut short by the host restarting":      {thisBoot, runMarker{Boot: "another-boot", Version: "1.0.0", Stopping: asked}, TypeForcedStop, Info, "The computer restarted before Ether finished closing", "It didn't crash"},
	} {
		t.Run(name, func(t *testing.T) {
			found, logs := startAfter(t, "1.0.0", tc.boot, tc.previous)
			if len(found) != 1 {
				t.Fatalf("want one problem, got %+v; logs: %s", found, logs)
			}
			if p := found[0]; p.Type != tc.typ || p.Severity != tc.severity || p.Headline != tc.headline || !strings.Contains(p.SummaryText, tc.summary) {
				t.Fatalf("got %s (%s) %q: %q", p.Type, p.Severity, p.Headline, p.SummaryText)
			}
		})
	}
}

// Without a boot identity on either side, a crash and a host restart look
// the same, so the start check says so in the log and raises nothing.
func TestUncleanStopWithoutABootIdentityRaisesNothing(t *testing.T) {
	for name, tc := range map[string]struct {
		boot     string
		previous runMarker
	}{
		"host can't say now":         {"", runMarker{Boot: "earlier-boot", Version: "1.0.0"}},
		"host couldn't say then":     {"this-boot", runMarker{Version: "1.0.0"}},
		"host can't say on either":   {"", runMarker{Version: "1.0.0"}},
		"stop cut short, can't tell": {"", runMarker{Boot: "earlier-boot", Version: "1.0.0", Stopping: time.Unix(1, 0)}},
	} {
		t.Run(name, func(t *testing.T) {
			found, logs := startAfter(t, "1.0.0", tc.boot, tc.previous)
			if len(found) != 0 || !strings.Contains(logs, "its host boot identity is unavailable") {
				t.Fatalf("want only the warning, got %+v; logs: %s", found, logs)
			}
		})
	}
}

func TestStopRequestIsKeptWithThePlaysItInterrupts(t *testing.T) {
	path := filepath.Join(t.TempDir(), "problems.running")
	playing := []InterruptedPlay{{ID: "play-1"}}
	s, _ := newTestService(t, Options{RunMarker: path, Version: "1.0.0", ActivePlays: func() []InterruptedPlay { return playing }})
	read := func() (m runMarker) {
		t.Helper()
		data, err := os.ReadFile(path)
		if err != nil || json.Unmarshal(data, &m) != nil {
			t.Fatalf("marker %q, err=%v", data, err)
		}
		return m
	}
	s.startRunMarker(t.Context())
	if m := read(); !m.Stopping.IsZero() || m.Version != "1.0.0" {
		t.Fatalf("running marker %+v", m)
	}
	s.StopRequested()
	// Shutdown ends the plays; the periodic refresh mustn't forget them.
	playing = nil
	s.saveRunMarker()
	if m := read(); m.Stopping.IsZero() || len(m.Plays) != 1 {
		t.Fatalf("stopping marker %+v", m)
	}
}

func TestStopRequestedBeforeTheStartCheckIsKept(t *testing.T) {
	path := filepath.Join(t.TempDir(), "problems.running")
	s, _ := newTestService(t, Options{RunMarker: path})
	s.StopRequested()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("the previous run's marker must be left for the start check, err=%v", err)
	}
	s.startRunMarker(t.Context())
	if s.marker.Stopping.IsZero() {
		t.Fatal("stop request lost")
	}
}

func TestCleanStopLeavesNoMarker(t *testing.T) {
	path := filepath.Join(t.TempDir(), "problems.running")
	s, _ := newTestService(t, Options{RunMarker: path})
	s.Start()
	s.StopRequested()
	s.Close()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("marker left after a clean stop, err=%v", err)
	}
}

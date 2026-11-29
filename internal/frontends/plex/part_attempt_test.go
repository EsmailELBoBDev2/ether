package plex

import (
	"net/http"
	"testing"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/playback"
)

type refusePartDownloadPolicy struct{ forwardedPolicy }

func (refusePartDownloadPolicy) AllowDownloads(*core.User) bool { return false }

func TestRefusedPartRecordsPlayAttemptButSkipsHead(t *testing.T) {
	f, mgr := issue94Fixture(t, false, "open")
	f.srv.setTestPolicy(&refusePartDownloadPolicy{})
	var attempts []playback.Event
	defer mgr.Subscribe(func(ev playback.Event) {
		if ev.Kind == "attempt" {
			attempts = append(attempts, ev)
		}
	})()

	const path = "/library/parts/1000000000000550/1759276800/file.mkv?download=1"
	if rec := f.request(t, http.MethodHead, path, nil); rec.Code != http.StatusForbidden || len(attempts) != 0 {
		t.Fatalf("HEAD returned %d with %d recorded attempts", rec.Code, len(attempts))
	}
	if rec := f.get(t, path); rec.Code != http.StatusForbidden || len(attempts) != 1 {
		t.Fatalf("GET returned %d with %d recorded attempts", rec.Code, len(attempts))
	}
	got := attempts[0]
	if got.Session == nil || got.Session.Experience == nil || got.Session.Key != fightClub.Key || got.Session.UserID != ownerUser.ID ||
		got.Error != http.StatusText(http.StatusForbidden) || got.Session.Experience.AttemptMS == nil {
		t.Fatalf("unexpected refusal event: %+v", got)
	}
}

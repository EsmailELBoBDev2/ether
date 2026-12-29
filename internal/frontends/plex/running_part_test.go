package plex

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/mediacheck"
)

// An app that reads an original file goes on with it while the database is away: from
// its first read on, the next one asks nothing. Nobody else gets in that way, and a new
// play of the title for the same app is looked up the whole way.
func TestTheNextPartOfARunningFileAsksForNothing(t *testing.T) {
	f, m := issue94Fixture(t, true, "open")
	const path = "/library/parts/1000000000000550/1759276800/file.mkv"
	down := false
	keeper := mediacheck.Keeper{Down: func() bool { return down }, Alone: func() bool { return true }, Now: time.Now, Window: time.Minute}
	read := func(target, token, client string, want int) {
		t.Helper()
		r := httptest.NewRequest(http.MethodGet, target, nil)
		r.RemoteAddr = "192.168.1.50:51000"
		r.Header.Set("X-Plex-Token", token)
		r.Header.Set("X-Plex-Client-Identifier", client)
		r.Header.Set("Range", "bytes=0-9")
		w := httptest.NewRecorder()
		play, credential := (Frontend{Server: f.srv}).Piece(r)
		if !keeper.Serve(f.srv, w, r, play, credential, false) {
			f.srv.ServeHTTP(w, r)
		}
		if w.Code != want || want == 206 && w.Body.Len() != 10 {
			t.Fatalf("%s for %s got %d with %d bytes, want %d, the database away: %v", target, client, w.Code, w.Body.Len(), want, down)
		}
	}
	read(path, ownerToken, "tv", 206)
	first, ok := m.SessionFor(ownerUser.ID, "tv", fightClub.Key)
	if !ok {
		t.Fatal("no play")
	}
	// Nothing can be looked up any more.
	f.catalog.mu.Lock()
	title := f.catalog.titles[fightClub.Key]
	delete(f.catalog.titles, fightClub.Key)
	f.catalog.mu.Unlock()
	down = true
	read(path, ownerToken, "tv", 206)
	read(path, ownerToken, "phone", 503)
	read(path, friendToken, "tv", 503)
	read("/library/parts/1000000000000551/1759276800/file.mkv", ownerToken, "tv", 503)

	// Back again, and the viewer may not see the title any more.
	down = false
	read(path, ownerToken, "tv", 404)
	down = true
	read(path, ownerToken, "tv", 503)

	down = false
	f.catalog.mu.Lock()
	f.catalog.titles[fightClub.Key] = title
	f.catalog.mu.Unlock()
	read(path, ownerToken, "tv", 206)
	m.Stop(first.ID)
	if _, ok := m.Session(first.ID); ok {
		t.Fatal("the play goes on")
	}
	read(path, ownerToken, "tv", 206)
	if next, ok := m.SessionFor(ownerUser.ID, "tv", fightClub.Key); !ok || next.ID == first.ID {
		t.Fatal("no new play")
	}
	down = true
	read(path, ownerToken, "tv", 206)
}

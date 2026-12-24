package livetv

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/braedonsaunders/ether/internal/core"
)

// The panel promises two streams for a sign-in and the provider gives one. A
// second viewer gets the next sign-in, or hears that the provider is full. A
// refused sign-in is asked once, never again and again.
func TestFullSignInGivesWayToTheNext(t *testing.T) {
	for name, tc := range map[string]struct {
		logins, refusing int // further sign-ins, and how many of those refuse everybody
		want             error
	}{
		"the only one":      {0, 0, ErrProviderBusy},
		"a free one":        {1, 0, nil},
		"all others refuse": {3, 3, ErrProviderBusy},
	} {
		t.Run(name, func(t *testing.T) {
			var mu sync.Mutex
			busy, asked := false, map[string]int{}
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				login := strings.Split(r.URL.Path, "/")[2]
				mu.Lock()
				asked[login]++
				refuse := login == "first" && busy || login != "first" && int(login[0]-'a') < tc.refusing
				if login == "first" && !refuse {
					busy = true
				}
				mu.Unlock()
				if refuse {
					w.WriteHeader(http.StatusForbidden)
					return
				}
				w.Header().Set("Content-Type", "video/mp2t")
				for r.Context().Err() == nil {
					if _, err := w.Write(make([]byte, 188*50)); err != nil {
						return
					}
					w.(http.Flusher).Flush()
				}
			}))
			defer up.Close()
			s := testService(t, Options{Transcoder: &fakeTranscoder{}, HTTPClient: up.Client()})
			two := &ProviderAccount{Status: "Active", MaxConnections: 2}
			src := Source{ID: "pool", Name: "Provider", LoginPool: true, Auth: &SourceAuth{Type: "xtream", Server: up.URL, Username: "first", Password: "secret"}, Account: two}
			for i := range tc.logins {
				id := string(rune('a' + i))
				src.Logins = append(src.Logins, ProviderLogin{ID: id, Username: id, Password: "other", Account: two})
			}
			data, err := s.encodeSource(src)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.o.DB.ExecContext(t.Context(), `INSERT INTO livetv_sources(id,data) VALUES(?,?)`, src.ID, data); err != nil {
				t.Fatal(err)
			}
			for _, n := range []string{"1", "2"} {
				if _, err := s.SaveChannel(t.Context(), Channel{ID: "c" + n, Name: "C" + n, Number: n, Kind: "iptv", Enabled: true, SourceID: src.ID, StreamURL: up.URL + "/live/first/secret/" + n + ".ts"}); err != nil {
					t.Fatal(err)
				}
			}
			caps := core.ClientCaps{ClientID: "tv", HLSContainers: []string{"mpegts"}}
			first, err := s.Tune(t.Context(), &core.User{ID: 1}, "c1", caps)
			if err != nil {
				t.Fatal(err)
			}
			watching, stop := context.WithCancel(t.Context())
			defer stop()
			out := newContinuousNotifyWriter()
			go s.ServeContinuous(out, httptest.NewRequest(http.MethodGet, "/stream.ts", nil).WithContext(watching), first.ID, &core.User{ID: 1})
			<-out.written
			mu.Lock()
			clear(asked)
			mu.Unlock()
			if _, err := s.Tune(t.Context(), &core.User{ID: 2}, "c2", caps); !errors.Is(err, tc.want) {
				t.Errorf("second viewer: %v, want %v", err, tc.want)
			}
			mu.Lock()
			defer mu.Unlock()
			for login, n := range asked {
				if plays := login == "a" && tc.want == nil; n > 1 && !plays {
					t.Errorf("sign-in %s was asked %d times", login, n)
				}
			}
			t.Logf("asked %v", asked)
		})
	}
}

// The provider gives one stream where the panel promises two. Somebody who
// changes the channel, and changes it again, gets the place of their own old
// stream, at the second press at the latest. A recording on another sign-in isn't stopped for it.
func TestFullSignInIsFreeWhenItsStreamEnds(t *testing.T) {
	var mu sync.Mutex
	busy := map[string]bool{}
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		login := strings.Split(r.URL.Path, "/")[2]
		mu.Lock()
		if busy[login] {
			mu.Unlock()
			w.WriteHeader(http.StatusForbidden)
			return
		}
		busy[login] = true
		mu.Unlock()
		defer func() { mu.Lock(); busy[login] = false; mu.Unlock() }()
		w.Header().Set("Content-Type", "video/mp2t")
		for r.Context().Err() == nil {
			if _, err := w.Write(make([]byte, 188*50)); err != nil {
				return
			}
			w.(http.Flusher).Flush()
		}
	}))
	defer up.Close()
	s := testService(t, Options{Transcoder: &fakeTranscoder{}, HTTPClient: up.Client()})
	account := func(streams int) *ProviderAccount {
		return &ProviderAccount{Status: "Active", MaxConnections: streams}
	}
	src := Source{ID: "pool", Name: "Provider", LoginPool: true, Auth: &SourceAuth{Type: "xtream", Server: up.URL, Username: "first", Password: "secret"}, Account: account(2),
		Logins: []ProviderLogin{{ID: "a", Username: "a", Password: "other", Account: account(1)}}}
	data, err := s.encodeSource(src)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.o.DB.ExecContext(t.Context(), `INSERT INTO livetv_sources(id,data) VALUES(?,?)`, src.ID, data); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"1", "2", "3", "4"} {
		if _, err := s.SaveChannel(t.Context(), Channel{ID: "c" + n, Name: "C" + n, Number: n, Kind: "iptv", Enabled: true, SourceID: src.ID, StreamURL: up.URL + "/live/first/secret/" + n + ".ts"}); err != nil {
			t.Fatal(err)
		}
	}
	watch := func(user int64, client, channel string) string {
		t.Helper()
		u := &core.User{ID: user}
		caps := core.ClientCaps{ClientID: client, HLSContainers: []string{"mpegts"}}
		info, err := s.Tune(t.Context(), u, channel, caps)
		if errors.Is(err, ErrProviderBusy) { // the provider said so only now: press again
			info, err = s.Tune(t.Context(), u, channel, caps)
		}
		if err != nil {
			t.Fatalf("%s on %s: %v", client, channel, err)
		}
		out := newContinuousNotifyWriter()
		ctx, stop := context.WithCancel(t.Context())
		t.Cleanup(stop)
		go s.ServeContinuous(out, httptest.NewRequest(http.MethodGet, "/stream.ts", nil).WithContext(ctx), info.ID, u)
		<-out.written
		return info.ID
	}
	watch(1, "tv", "c1")
	recording := watch(2, "recorder", "c2") // the first sign-in is full now
	active := &dvrRecorder{userID: 2}
	active.session.Store(&recording)
	s.recorder = &dvrRuntime{s: s, active: map[string]*dvrRecorder{"job": active}}
	defer func() { s.recorder = nil }()
	watch(1, "tv", "c3")
	watch(1, "tv", "c4")
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sessions[recording] == nil {
		t.Fatal("the recording was stopped")
	}
}

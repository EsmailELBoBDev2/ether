package livetv

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/braedonsaunders/ether/internal/core"
)

// A channel is unavailable once the provider told somebody who tuned in that
// each of its streams is removed, until one opens again. Nobody else asks the
// provider: a running service opens no channel by itself.
func TestChannelHealthComesFromUse(t *testing.T) {
	ctx := t.Context()
	var requests atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusGone)
	}))
	defer up.Close()
	s := testService(t, Options{HTTPClient: up.Client()})
	c, err := s.SaveChannel(ctx, Channel{ID: "ch", Name: "Test", Number: "1", Kind: "iptv", Enabled: true, StreamSources: []StreamSource{
		{ID: "one", URL: up.URL + "/1.ts", Enabled: true}, {ID: "two", URL: up.URL + "/2.ts", Enabled: true},
	}})
	if err != nil {
		t.Fatal(err)
	}
	health := func(want string) {
		t.Helper()
		summaries, err := s.ChannelSummaries(ctx)
		if err != nil || len(summaries) != 1 || summaries[0].Health != want {
			t.Fatalf("%+v, %v, want health %q", summaries, err, want)
		}
		if state := s.channelWatchHealth(ctx, c, s.o.Now()); (state == watchChannelHealthy) != (want == "") {
			t.Fatalf("offered for live events: %v", state)
		}
	}
	health("")
	if requests.Load() != 0 {
		t.Fatal("the channel was opened before anybody tuned in")
	}
	if _, err := s.Tune(ctx, &core.User{ID: 1}, c.ID, core.ClientCaps{ClientID: "tv"}); err == nil {
		t.Fatal("a removed stream played")
	}
	health(channelUnavailable)
	// One stream that opens is enough, and a busy provider removes nothing.
	s.recordSourceHealth(c.ID, c.StreamSources[1], nil, true)
	health("")
	for _, src := range c.StreamSources {
		s.recordSourceHealth(c.ID, src, providerResponseError(http.StatusServiceUnavailable), false)
	}
	if got := s.channelHealth(c); got != "" {
		t.Fatalf("a busy provider made the channel %q", got)
	}
}

package livetv

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
	"github.com/braedonsaunders/ether/internal/transcode"
)

// movingProvider sends one channel at whatever address it is asked for, and notes which.
type movingProvider struct {
	*httptest.Server
	mu    sync.Mutex
	asked []string
}

func newMovingProvider(t *testing.T) *movingProvider {
	t.Helper()
	p := &movingProvider{}
	p.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.mu.Lock()
		p.asked = append(p.asked, r.URL.Path)
		p.mu.Unlock()
		if strings.HasSuffix(r.URL.Path, ".m3u8") {
			fmt.Fprint(w, "#EXTM3U\n#EXT-X-TARGETDURATION:2\n#EXTINF:2,\ncut.ts\n")
			return
		}
		w.Header().Set("Content-Type", "video/mp2t")
		for g := (&tsGen{cc: map[int]byte{}, dts: 90000, gop: 25}); ; { // like a live channel, until Ether hangs up
			if _, err := w.Write(g.next()); err != nil {
				return
			}
			w.(http.Flusher).Flush()
			select {
			case <-r.Context().Done():
				return
			case <-time.After(5 * time.Millisecond):
			}
		}
	}))
	t.Cleanup(p.Close)
	return p
}

func (p *movingProvider) last() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.asked) == 0 {
		return ""
	}
	return p.asked[len(p.asked)-1]
}

// carries loads a source whose one channel is at path, as its refresh does.
func (p *movingProvider) carries(t *testing.T, s *Service, path string) Channel {
	t.Helper()
	if _, err := s.ImportSource(t.Context(), Source{ID: "a", Name: "a", MaxConnections: 1,
		Playlist: "#EXTM3U\n#EXTINF:-1 tvg-id=\"news\",News\n" + p.URL + path + "\n"}); err != nil {
		t.Fatal(err)
	}
	all, err := s.Channels(t.Context())
	if err != nil || len(all) != 1 {
		t.Fatalf("channels: %d, %v", len(all), err)
	}
	return all[0]
}

// A source gives a channel a new address at a refresh. Who watches goes on with the old
// one, and whoever joins shares it, on an account for one line too. Once the old one
// ends, the new one is opened. The owner's own new address counts at once.
func TestViewersStayOnAChannelThatMoves(t *testing.T) {
	provider := newMovingProvider(t)
	tc := &stagedIPTVTranscoder{info: stagedIPTVInfo()}
	s := testService(t, Options{DB: store.OpenTest(t), HTTPClient: provider.Client(), Transcoder: tc})
	ctx := t.Context()
	c := provider.carries(t, s, "/one")
	u := &core.User{ID: 1}
	app := func(id string) core.ClientCaps {
		return core.ClientCaps{Product: "Vela", Protocol: "vela", ClientID: id, VideoCodecs: []string{"h264"}, AudioCodecs: []string{"aac"}, HLSContainers: []string{"mpegts"}}
	}
	watching, err := s.Tune(ctx, u, c.ID, app("one"))
	if err != nil {
		t.Fatal(err)
	}
	viewer := liveSessionByID(s, watching.ID)
	input, grant := onlyGrant(t, s)

	moved := provider.carries(t, s, "/two")
	if moved.ID != c.ID || !strings.HasSuffix(moved.StreamURL, "/two") {
		t.Fatalf("the refresh left %s at %s", moved.ID, moved.StreamURL)
	}
	if viewer.isClosed() || grant.ctx.Err() != nil || grant.moved.Load() {
		t.Fatal("a refresh took the picture away")
	}
	if _, err := s.getSession(ctx, watching.ID, u); err != nil {
		t.Fatalf("the next piece: %v", err)
	}

	joined, err := s.Tune(ctx, &core.User{ID: 2}, c.ID, app("two"))
	if err != nil {
		t.Fatalf("joining a running channel after the refresh: %v", err)
	}
	if got := provider.last(); got != "/one" {
		t.Fatalf("whoever joined opened %s", got)
	}

	p := viewer.owned.relay
	p.recover(ctx, "relay ended")
	if got := input.inputURL; !strings.HasSuffix(got, "/two") {
		t.Fatalf("once the old address ended, %s was opened", got)
	}

	c, err = s.Channel(ctx, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	c.OwnerStreamSources = true
	c.StreamSources[0].URL = provider.URL + "/three"
	c.StreamURL = c.StreamSources[0].URL
	if _, err := s.SaveChannel(ctx, c); err != nil {
		t.Fatal(err)
	}
	if grant := grantOf(s, input); grant == nil || !grant.needsStreamRenewal(s.clockNow()) {
		t.Fatal("the owner's new address waits")
	}
	if viewer.isClosed() || liveSessionByID(s, joined.ID) == nil {
		t.Fatal("a save took the picture away")
	}
	now, src, still := p.storedInput(ctx, input)
	if err := p.switchSource(ctx, input, now, src, false); !still || err != nil {
		t.Fatalf("still an input: %t, %v", still, err)
	}
	if got := input.inputURL; !strings.HasSuffix(got, "/three") || grantOf(s, input).needsStreamRenewal(s.clockNow()) {
		t.Fatalf("the owner's address: %s", got)
	}

	c.Enabled = false
	if _, err := s.SaveChannel(ctx, c); err != nil {
		t.Fatal(err)
	}
	if !viewer.isClosed() {
		t.Fatal("a channel that is off still runs")
	}
}

// The two other ways to a picture take the stored address as well.
func TestEveryPathOpensTheStoredAddress(t *testing.T) {
	provider := newMovingProvider(t)
	s := testService(t, Options{DB: store.OpenTest(t), HTTPClient: provider.Client()})
	ctx := t.Context()
	c := provider.carries(t, s, "/one.m3u8")
	if err := normalizeStreamSources(&c); err != nil {
		t.Fatal(err)
	}

	untouched := &passthroughProducer{s: s, c: c, src: c.StreamSources[0], log: s.logger(), tl: newOwnedTimeline(c.ID, s.logger(), nil, 0, nil)}
	if err := untouched.open(ctx, untouched.src, untouched.src.URL, nil, false); err != nil {
		t.Fatal(err)
	}
	provider.carries(t, s, "/two.m3u8")
	if !untouched.failover(ctx) || !strings.HasSuffix(untouched.raw, "/two.m3u8") || !strings.HasSuffix(provider.last(), "/two.m3u8") {
		t.Fatalf("passthrough opened %s", provider.last())
	}
	untouched.releaseInput()

	converted := &providerBroadcastPlanner{s: s, channel: c, format: transcode.RawFormat{Width: 64, Height: 36, FPSNum: 25, FPSDen: 1, SampleRate: 48000, Channels: 2, PixelFormat: "yuv420p"},
		ladder: newSteadyLadder(), runner: &broadcastFakeRunner{decoder: func(_ context.Context, req transcode.DecoderRequest) (transcode.Decoder, error) {
			return &broadcastFakeDecoder{origin: time.Now(), format: req.Format, closed: make(chan struct{})}, nil
		}}}
	decoder, release, err := converted.open(ctx)
	if err != nil {
		t.Fatal(err)
	}
	converted.mu.Lock()
	at := converted.attempt.src.URL
	converted.mu.Unlock()
	_ = decoder.Close()
	release()
	converted.link.close(s)
	if !strings.HasSuffix(at, "/two.m3u8") {
		t.Fatalf("converted opened %s", at)
	}
}

// Who watches a channel that the owner merges into another one stays on it. Nobody new
// gets there.
func TestAMergedChannelKeepsItsViewers(t *testing.T) {
	s := testService(t, Options{DB: store.OpenTest(t)})
	ctx := t.Context()
	save := func(c Channel) Channel {
		t.Helper()
		c, err := s.SaveChannel(ctx, c)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	hd := save(Channel{ID: "hd", Name: "News HD", Number: "1", Kind: "iptv", Enabled: true, StreamURL: "https://a.invalid/hd.ts"})
	u := core.User{ID: 1}
	viewer := &session{ctx: ctx, user: u, ready: true, info: SessionInfo{ID: "viewer", UserID: 1, Channel: hd}}
	s.mu.Lock()
	s.sessions["viewer"] = viewer
	s.mu.Unlock()
	save(Channel{ID: "news", Name: "News", Number: "2", Kind: "iptv", Enabled: true, StreamURL: "https://a.invalid/sd.ts",
		InputMerge: &ChannelInputMerge{Match: "all", Rules: []OwnerGroupRule{{Field: "name", Op: "is", Value: "News HD"}}}})
	hd, err := s.Channel(ctx, hd.ID)
	if err != nil {
		t.Fatal(err)
	}
	if hd.MergedInto == "" {
		t.Fatal("the rule merged nothing")
	}
	if viewer.isClosed() {
		t.Fatal("merging took the picture away")
	}
	if _, err := s.getSession(ctx, "viewer", &u); err != nil {
		t.Fatalf("the next piece: %v", err)
	}
	if s.audienceAllowed(ctx, &u, hd) {
		t.Fatal("a merged channel is still offered")
	}
}

// The owner turns the films of a channel round. The one that is on runs to its end, and
// the new order counts from there.
func TestANewOrderWaitsForTheNextProgramme(t *testing.T) {
	now := time.Date(2026, 12, 28, 20, 0, 0, 0, time.UTC)
	s := testService(t, Options{DB: store.OpenTest(t), Now: func() time.Time { return now }})
	ctx := t.Context()
	c := Channel{ID: "films", Name: "Films", Number: "7", Kind: "virtual", Enabled: true, Epoch: now.Add(-10 * time.Minute),
		Items: []Item{{Key: core.MovieKey(1), Title: "One", DurationMS: time.Hour.Milliseconds()}, {Key: core.MovieKey(2), Title: "Two", DurationMS: time.Hour.Milliseconds()}}}
	if _, err := s.SaveChannel(ctx, c); err != nil {
		t.Fatal(err)
	}
	plan := func() []Programme {
		return s.snapshotBroadcastSchedule(ctx, c, now, now.Add(2*time.Hour), true)
	}
	s.noteVirtualGuideDemand(c.ID, true)
	if err := s.refreshVirtualGuide(ctx); err != nil {
		t.Fatal(err)
	}
	p := &scheduleBroadcastPlanner{s: s, channel: c, window: plan()}
	if len(p.window) == 0 || p.window[0].Item.Key != core.MovieKey(1) {
		t.Fatalf("on now: %+v", p.window)
	}
	on := p.window[0]
	s.broadcasts.mu.Lock()
	s.broadcasts.outputs = map[broadcastKey]*broadcast{{channelID: c.ID}: {planner: p}}
	s.broadcasts.mu.Unlock()
	defer func() {
		s.broadcasts.mu.Lock()
		s.broadcasts.outputs = nil
		s.broadcasts.mu.Unlock()
	}()

	c.Items[0], c.Items[1] = c.Items[1], c.Items[0]
	if _, err := s.SaveChannel(ctx, c); err != nil {
		t.Fatal(err)
	}
	if err := s.refreshVirtualGuide(ctx); err != nil {
		t.Fatal(err)
	}
	fresh := plan()
	if len(fresh) == 0 || fresh[0].Item.Key != core.MovieKey(2) {
		t.Fatalf("the guide after the save: %+v", fresh)
	}
	if got := p.air(); got.Items[0].Key != core.MovieKey(2) {
		t.Fatal("the running channel did not hear of the save")
	}
	held := p.afterHeld(ctx, fresh, now, now.Add(2*time.Hour))
	if len(held) < 2 || broadcastProgrammeID(held[0]) != broadcastProgrammeID(on) || held[1].Start.After(on.End) || !held[1].End.After(on.End) {
		t.Fatalf("after the save: %+v", held)
	}
	now = on.End
	if later := p.afterHeld(ctx, plan(), now, now.Add(2*time.Hour)); len(later) == 0 || later[0].Item.Key != plan()[0].Item.Key || p.held != nil {
		t.Fatalf("after its end: %+v", later)
	}
}

// An input that an add-on opened is still the stored one, whatever address and headers
// the add-on gave. Only another reference is another input.
func TestAnAddOnsInputStaysWithItsReference(t *testing.T) {
	stored := StreamSource{ID: "a", URL: "plugin://p/one", Enabled: true}
	opened := stored
	opened.URL, opened.streamOpenURL, opened.Headers = "https://a.invalid/today.ts", stored.URL, map[string]string{"Referer": "https://a.invalid/"}
	c := Channel{ID: "c", Name: "Another name", StreamSources: []StreamSource{stored}}
	if inputMoved(c, opened) {
		t.Fatal("a new name moved the input")
	}
	c.StreamSources[0].URL = "plugin://p/two"
	if !inputMoved(c, opened) {
		t.Fatal("another reference is not opened")
	}
}

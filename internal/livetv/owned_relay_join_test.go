package livetv

import (
	"context"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
)

func TestPressDuringSharedRecovery(t *testing.T) {
	var opens atomic.Int32
	client := &http.Client{Transport: lifecycleTransport(func(r *http.Request) (*http.Response, error) {
		opens.Add(1)
		return &http.Response{StatusCode: 503, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
	})}
	s := testService(t, Options{CanPlay: func(*core.User, bool, time.Time) bool { return false }, HTTPClient: client, Transcoder: &decisionTranscoder{}})
	src := StreamSource{ID: "one", Enabled: true, URL: "http://one.invalid/live"}
	c := Channel{ID: "news", Kind: "iptv", Enabled: true, StreamSources: []StreamSource{src}}
	viewer := func(id string) *session {
		ctx, cancel := context.WithCancel(t.Context())
		t.Cleanup(cancel)
		return &session{ctx: ctx, cancel: cancel, info: SessionInfo{ID: id, Channel: c}}
	}
	first := viewer("first")
	raw, _, headers, err := s.resolveSessionSource(t.Context(), first, c, &src)
	if err != nil {
		t.Fatal(err)
	}
	first.inputSource, first.inputURL, first.inputHeaders = src, raw, headers
	info := core.MediaInfo{Container: "mpegts"}
	dec, cut, _ := s.relayPlan(first, info)
	caps := relayCaps(first.caps)
	p := s.newRelayProducer(first, info, caps, dec, cut)
	p.tl.window = []*ownedSegment{{dur: cut, ext: "ts", data: []byte("last")}}
	p.tl.inputFailed = true
	sh := &sharedRelay{p: p, refs: 1, stop: func() {}}
	s.direct.relays = map[relayOutputKey]*sharedRelay{outputKey(first, caps, dec, cut): sh}
	if _, err := s.SaveChannel(t.Context(), Channel{ID: c.ID, Name: "News", Number: "1", Kind: "iptv", Enabled: true, StreamURL: src.URL}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Tune(t.Context(), &core.User{ID: 1}, c.ID, core.ClientCaps{}); err != core.ErrUnauthorized || sh.refs != 1 {
		t.Fatalf("unauthorized tune: %v", err)
	}
	second := viewer("second")
	defer s.revokeInput(second)
	other := viewer("different")
	other.caps.MaxHeight = 720
	if s.joinRecoveringRelay(other, src, headers) {
		t.Fatal("shared across output keys")
	}
	other.caps.MaxHeight = 0
	plugin := src
	plugin.streamOpenURL = "plugin://test/live"
	if s.joinRecoveringRelay(other, plugin, headers) {
		t.Fatal("shared plugin source")
	}
	sh.stopping = make(chan struct{})
	if s.joinRecoveringRelay(other, src, headers) {
		t.Fatal("joined stopping output")
	}
	sh.stopping = nil
	changed := src
	changed.URL += "/other"
	if s.joinRecoveringRelay(other, changed, headers) {
		t.Fatal("shared across inputs")
	}
	if s.joinRecoveringRelay(other, src, http.Header{"X-Source": {"changed"}}) {
		t.Fatal("shared across headers")
	}
	p.tl.inputFailed = false
	if s.joinRecoveringRelay(other, src, headers) {
		t.Fatal("changed healthy tune")
	}
	p.tl.inputFailed = true
	if err := s.startIPTV(t.Context(), second, nil); err != nil {
		t.Fatalf("second start: %v, %d extra opens", err, opens.Load())
	}
	if second.owned == nil || second.owned.tl != p.tl || sh.refs != 2 || opens.Load() != 0 {
		t.Fatalf("refs %d, extra opens %d", sh.refs, opens.Load())
	}
	s.sharedRelayLease(outputKey(first, caps, dec, cut), sh).close()
	if sh.refs != 1 {
		t.Fatal("first viewer took down the second")
	}
	third := viewer("third")
	if err := s.startIPTV(t.Context(), third, nil); err != nil {
		t.Fatal(err)
	}
	defer third.owned.close()
	p.tl.ingest(&ownedSegment{dur: 2 * time.Second, ext: "ts", data: []byte("back")})
	if second.owned.tl.inputFailed {
		t.Fatal("viewer lost the returning media")
	}
	p.tl.fail(core.ErrNotAvailable)
	if second.owned.tl.err != core.ErrNotAvailable || s.joinRecoveringRelay(other, src, headers) {
		t.Fatal("failed recovery did not end for both")
	}
	second.owned.close()
	if sh.refs != 1 {
		t.Fatal("second viewer took the first one down")
	}
}

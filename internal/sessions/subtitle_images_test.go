package sessions

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/transcode"
)

type imageWindowTestPlayback struct{ *fakeResourcePlayback }

func (imageWindowTestPlayback) ImageSubtitleInput(context.Context, string) (string, func() bool, error) {
	return "", nil, core.ErrNotAvailable
}

type imageWindowTestExtractor struct {
	fakeBrokerTranscoder
	extract func(context.Context) error
}

func (e imageWindowTestExtractor) ImageSubtitleWindow(ctx context.Context, _ string, _ core.StreamInfo, _, _ time.Duration, _ core.MediaInfo, _ func(context.Context) (string, func() bool, error)) (transcode.ImageSubtitleArtifact, error) {
	return transcode.ImageSubtitleArtifact{}, e.extract(ctx)
}

func TestPGSWindowDeadlineAndPendingResponses(t *testing.T) {
	for _, tc := range []struct {
		name       string
		err        error
		wait       bool
		status     int
		retryAfter string
		bodyStatus string
		bodyCode   string
	}{
		{name: "deadline", wait: true, status: http.StatusBadGateway, bodyStatus: "error", bodyCode: "subtitle_window_unavailable"},
		{name: "pending", err: transcode.ErrImageSubtitlePending, status: http.StatusAccepted, retryAfter: "1", bodyStatus: "pending"},
		{name: "failure", err: errors.New("source read failed"), status: http.StatusBadGateway, bodyStatus: "error", bodyCode: "subtitle_window_unavailable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ps := &core.PlaySession{Source: &revisionSource{Reader: bytes.NewReader(nil), id: "release", name: "video.mkv", size: 1}}
				s := &brokerSession{playID: "play", grant: "grant"}
				s.public.ID = "session"
				p := imageWindowTestPlayback{&fakeResourcePlayback{
					fakePlayback: &fakePlayback{sessions: map[string]*core.PlaySession{s.playID: ps}},
				}}
				now := time.Now()
				extract := func(ctx context.Context) error {
					if deadline, ok := ctx.Deadline(); !ok || deadline.Sub(now) != 20*time.Second {
						t.Fatalf("extraction deadline = %v, want 20s from request start", deadline)
					}
					if !core.IsSubtitleWindowRead(ctx) || core.IsSubtitleRead(ctx) {
						t.Fatal("extraction did not use the request-scoped window read context")
					}
					if tc.wait {
						<-ctx.Done()
						if !errors.Is(ctx.Err(), context.DeadlineExceeded) {
							t.Fatalf("extraction ended with %v, want deadline exceeded", ctx.Err())
						}
						return ctx.Err()
					}
					return tc.err
				}
				b := &Broker{deps: BrokerDeps{Playback: p, Transcoder: imageWindowTestExtractor{extract: extract}}}
				track := core.StreamInfo{Index: 3, Type: "subtitle", Codec: "pgs"}
				req := httptest.NewRequest(http.MethodGet, imageSubtitleURL(s, ps, track, "pgs")+"&window=0", nil)
				w := httptest.NewRecorder()
				b.serveImageSubtitle(w, req, s, ps, track, "pgs")
				if w.Code != tc.status || w.Header().Get("Retry-After") != tc.retryAfter {
					t.Fatalf("window status = %d, Retry-After = %q, want %d, %q", w.Code, w.Header().Get("Retry-After"), tc.status, tc.retryAfter)
				}
				var body struct {
					Status string `json:"status"`
					Code   string `json:"code"`
					Window *int   `json:"window"`
				}
				if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
					t.Fatal(err)
				}
				if body.Status != tc.bodyStatus || body.Code != tc.bodyCode || body.Window == nil || *body.Window != 0 {
					t.Fatalf("window response = %s, want status %q, code %q and window 0", w.Body, tc.bodyStatus, tc.bodyCode)
				}
			})
		})
	}
}

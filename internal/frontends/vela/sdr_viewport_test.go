package vela

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/braedonsaunders/ether/internal/frontend"
	"github.com/braedonsaunders/ether/internal/frontend/kit/ids"
)

func TestPlaybackSDRViewportDeclaration(t *testing.T) {
	movie := frontend.MovieKey(603)
	for _, tc := range []struct {
		name, hdr, viewport   string
		wantWidth, wantHeight int
	}{
		{"omitted", "", "", 0, 0},
		{"SDR", `,"hdr":[]`, `,"sdrViewport":{"maxWidth":1920,"maxHeight":1080}`, 1920, 1080},
		{"HDR10", `,"hdr":["hdr10"]`, `,"sdrViewport":{"maxWidth":1920,"maxHeight":1080}`, 0, 0},
		{"HLG", `,"hdr":["hlg"]`, `,"sdrViewport":{"maxWidth":1920,"maxHeight":1080}`, 0, 0},
		{"Dolby Vision", `,"hdr":["dv"]`, `,"sdrViewport":{"maxWidth":1920,"maxHeight":1080}`, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sessions := &versionsSessionsFake{}
			handler := mountVersionsVela(t, movie, &versionsEditionsFake{}, &versionsHandlesFake{item: movie}, sessions)
			called := false
			sessions.planFunc = func(_ context.Context, req frontend.PlanRequest) (frontend.PlayPlan, error) {
				called = true
				opts := req.Intent.Options
				if opts.SDRViewportMaxWidth != tc.wantWidth || opts.SDRViewportMaxHeight != tc.wantHeight {
					t.Errorf("viewport options = %dx%d, want %dx%d", opts.SDRViewportMaxWidth, opts.SDRViewportMaxHeight, tc.wantWidth, tc.wantHeight)
				}
				if opts.MaxWidth != 3840 || opts.MaxHeight != 2160 {
					t.Errorf("ordinary size limits changed: %+v", opts)
				}
				return retryPlayPlan(), nil
			}
			body := `{"idempotencyKey":"viewport","titleId":"` + ids.RatingKeyGUID(movie) +
				`","positionSeconds":0,"client":{"device":{"id":"dev-1"},"maxWidth":3840,"maxHeight":2160` + tc.hdr + `}` + tc.viewport + `}`
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, velaReq(http.MethodPost, "/vela/v0/playback", body))
			if !called || w.Code != http.StatusOK {
				t.Fatalf("playback did not reach the plan successfully: status=%d body=%s", w.Code, w.Body.String())
			}
		})
	}
}

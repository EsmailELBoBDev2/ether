package vela

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/braedonsaunders/ether/internal/frontend"
	"github.com/braedonsaunders/ether/internal/frontend/kit/ids"
)

func TestVelaAdvertisesSDRViewport(t *testing.T) {
	movie := frontend.MovieKey(603)
	handler := mountVersionsVela(t, movie, &versionsEditionsFake{}, &versionsHandlesFake{item: movie}, &versionsSessionsFake{})
	for _, tc := range []struct {
		method, path, body string
	}{
		{http.MethodGet, "/vela/v0/capabilities", ""},
		{http.MethodPost, "/vela/v0/negotiate", `{"idempotencyKey":"viewport-negotiate","client":{"protocolVersions":[0],"device":{"id":"dev-1","appVersion":"0.2.0"}}}`},
	} {
		t.Run(tc.path, func(t *testing.T) {
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, velaReq(tc.method, tc.path, tc.body))
			if w.Code != http.StatusOK {
				t.Fatalf("status = %d, body = %s", w.Code, w.Body.String())
			}
			type capabilities struct {
				Features map[string]json.RawMessage `json:"features"`
			}
			var doc struct {
				capabilities
				Negotiated capabilities `json:"capabilities"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &doc); err != nil {
				t.Fatal(err)
			}
			caps := doc.capabilities
			if tc.method == http.MethodPost {
				caps = doc.Negotiated
			}
			if feature := caps.Features["sdrViewport"]; string(feature) != `{"available":true}` {
				t.Fatalf("sdrViewport = %s, want {\"available\":true}", feature)
			}
		})
	}
}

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

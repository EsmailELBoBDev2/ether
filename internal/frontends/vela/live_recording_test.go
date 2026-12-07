package vela

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/frontend"
	"github.com/braedonsaunders/ether/internal/frontend/frontendtest"
)

type liveRecorderFake struct {
	frontend.LiveTV
	access    error
	scheduled []frontend.LiveRecording
	rules     []frontend.LiveRecordingRule
	cancelled []string
	from      time.Time
}

func (f *liveRecorderFake) VisibleTo(context.Context, *frontend.User) bool { return true }
func (f *liveRecorderFake) GuidePage(context.Context, *frontend.Viewer, frontend.LiveGuidePageQuery) (frontend.LiveGuidePage, error) {
	return frontend.LiveGuidePage{}, nil
}
func (f *liveRecorderFake) LiveRecordAccess(context.Context, *frontend.Viewer) error { return f.access }
func (f *liveRecorderFake) LiveRecordings(_ context.Context, _ *frontend.Viewer, from, _ time.Time) ([]frontend.LiveRecording, []frontend.LiveRecordingRule, error) {
	if f.access != nil {
		return nil, nil, f.access
	}
	f.from = from
	return f.scheduled, f.rules, nil
}
func (f *liveRecorderFake) RecordLiveProgramme(_ context.Context, _ *frontend.Viewer, id string) (frontend.LiveRecording, error) {
	if f.access != nil {
		return frontend.LiveRecording{}, f.access
	}
	if id == "gone" {
		return frontend.LiveRecording{}, core.ErrNotFound
	}
	rec := frontend.LiveRecording{ID: "job-1", ProgrammeID: id, ChannelID: "news", Title: "News at ten",
		Start: time.Date(2026, 12, 8, 22, 0, 0, 0, time.UTC), End: time.Date(2026, 12, 8, 23, 0, 0, 0, time.UTC), Status: "scheduled"}
	f.scheduled = append(f.scheduled, rec)
	return rec, nil
}
func (f *liveRecorderFake) RecordLiveSeries(_ context.Context, _ *frontend.Viewer, id string) (frontend.LiveRecordingRule, error) {
	rule := frontend.LiveRecordingRule{ID: "rule-1", Title: "News at ten", ProgrammeID: id}
	f.rules = append(f.rules, rule)
	return rule, nil
}
func (f *liveRecorderFake) CancelLiveRecording(_ context.Context, _ *frontend.Viewer, id string) error {
	if id == "elsewhere" {
		return frontend.ErrLiveRecordingElsewhere
	}
	f.cancelled = append(f.cancelled, id)
	return nil
}
func (f *liveRecorderFake) DeleteLiveRecordingRule(_ context.Context, _ *frontend.Viewer, id string) error {
	if id != "rule-1" {
		return core.ErrNotFound
	}
	f.cancelled = append(f.cancelled, id)
	return nil
}

func TestLiveRecordingRoutes(t *testing.T) {
	seal, err := encryption(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	fake := &liveRecorderFake{}
	i := &instance{seal: seal, host: frontend.Host{Identity: identityFake{}, Experience: frontendtest.Experience{}, LiveTV: fake}}
	call := func(h http.HandlerFunc, method, target, id string, payload any) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, target, nil)
		r.Header.Set("Authorization", "Bearer token")
		r.Header.Set("X-Vela-Device-Id", "device")
		if id != "" {
			r.SetPathValue("id", id)
		}
		if payload != nil {
			raw, _ := json.Marshal(payload)
			r = r.WithContext(context.WithValue(r.Context(), bodyKey{}, json.RawMessage(raw)))
		}
		w := httptest.NewRecorder()
		h(w, r)
		return w
	}
	decode := func(w *httptest.ResponseRecorder) map[string]any {
		t.Helper()
		var out map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatalf("%d %s: %v", w.Code, w.Body.String(), err)
		}
		return out
	}

	feature, ok := i.liveRecordingFeature(httptest.NewRequest(http.MethodGet, "/", nil), &frontend.Viewer{ID: 1}, true)
	if !ok || feature["available"] != true || feature["series"] != true {
		t.Fatalf("feature for an allowed viewer = %v", feature)
	}

	w := call(i.recordLive, http.MethodPost, "/vela/v0/live/recordings", "", map[string]any{"idempotencyKey": "a", "programmeId": "news-1"})
	if w.Code != http.StatusOK {
		t.Fatalf("record: %d %s", w.Code, w.Body.String())
	}
	rec := decode(w)["recording"].(map[string]any)
	if rec["id"] != "job-1" || rec["programmeId"] != "news-1" || rec["status"] != "scheduled" || rec["start"] != "2026-12-08T22:00:00Z" || rec["ruleId"] != nil {
		t.Fatalf("recording wire = %v", rec)
	}
	w = call(i.recordLive, http.MethodPost, "/vela/v0/live/recordings", "", map[string]any{"idempotencyKey": "b", "programmeId": "news-1", "series": true})
	if rule := decode(w)["rule"].(map[string]any); w.Code != http.StatusOK || rule["id"] != "rule-1" || rule["name"] != "News at ten" {
		t.Fatalf("series: %d %v", w.Code, rule)
	}
	if w := call(i.recordLive, http.MethodPost, "/vela/v0/live/recordings", "", map[string]any{"idempotencyKey": "c", "programmeId": "gone"}); w.Code != http.StatusNotFound {
		t.Fatalf("unknown programme: %d", w.Code)
	}
	if w := call(i.recordLive, http.MethodPost, "/vela/v0/live/recordings", "", map[string]any{"idempotencyKey": "d"}); w.Code != http.StatusBadRequest {
		t.Fatalf("missing programme: %d", w.Code)
	}

	w = call(i.liveRecordings, http.MethodGet, "/vela/v0/live/recordings?from=2026-12-08T20:00:00Z&until=2026-12-09T02:00:00Z", "", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("list: %d %s", w.Code, w.Body.String())
	}
	list := decode(w)
	if len(list["items"].([]any)) != 1 || len(list["rules"].([]any)) != 1 || !fake.from.Equal(time.Date(2026, 12, 8, 20, 0, 0, 0, time.UTC)) {
		t.Fatalf("list = %v", list)
	}
	if w := call(i.liveRecordings, http.MethodGet, "/vela/v0/live/recordings?from=2026-12-01T00:00:00Z&until=2026-12-09T00:00:00Z", "", nil); w.Code != http.StatusBadRequest {
		t.Fatalf("an eight-day window: %d", w.Code)
	}

	if w := call(i.cancelLiveRecording, http.MethodDelete, "/vela/v0/live/recordings/job-1", "job-1", map[string]any{"idempotencyKey": "e"}); w.Code != http.StatusOK || decode(w)["accepted"] != true {
		t.Fatalf("cancel: %d %s", w.Code, w.Body.String())
	}
	if w := call(i.cancelLiveRecording, http.MethodDelete, "/vela/v0/live/recordings/elsewhere", "elsewhere", map[string]any{"idempotencyKey": "f"}); w.Code != http.StatusConflict {
		t.Fatalf("running on another node: %d", w.Code)
	}
	if w := call(i.deleteLiveRecordingRule, http.MethodDelete, "/vela/v0/live/recording-rules/rule-1", "rule-1", map[string]any{"idempotencyKey": "g"}); w.Code != http.StatusOK {
		t.Fatalf("delete rule: %d", w.Code)
	}
	if w := call(i.deleteLiveRecordingRule, http.MethodDelete, "/vela/v0/live/recording-rules/other", "other", map[string]any{"idempotencyKey": "h"}); w.Code != http.StatusNotFound {
		t.Fatalf("another viewer's rule: %d", w.Code)
	}

	// A viewer the owner has not allowed: the feature says why, every route refuses.
	fake.access = frontend.ErrLiveRecordingNotAllowed
	feature, _ = i.liveRecordingFeature(httptest.NewRequest(http.MethodGet, "/", nil), &frontend.Viewer{ID: 1}, true)
	if feature["available"] != false || feature["reason"] != "not_allowed" {
		t.Fatalf("feature for a viewer without permission = %v", feature)
	}
	if w := call(i.recordLive, http.MethodPost, "/vela/v0/live/recordings", "", map[string]any{"idempotencyKey": "i", "programmeId": "news-1"}); w.Code != http.StatusForbidden {
		t.Fatalf("record without permission: %d", w.Code)
	}
	if w := call(i.liveRecordings, http.MethodGet, "/vela/v0/live/recordings?from=2026-12-08T20:00:00Z&until=2026-12-09T02:00:00Z", "", nil); w.Code != http.StatusForbidden {
		t.Fatalf("list without permission: %d", w.Code)
	}
	fake.access = frontend.ErrLiveRecordingOff
	if feature, _ = i.liveRecordingFeature(httptest.NewRequest(http.MethodGet, "/", nil), &frontend.Viewer{ID: 1}, true); feature["reason"] != "dvr_off" {
		t.Fatalf("feature with no recorder = %v", feature)
	}
}

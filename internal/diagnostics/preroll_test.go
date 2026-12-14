package diagnostics

import (
	"strings"
	"testing"
	"time"
)

func TestRecordingHistoryRetainsStalledReceiptAndScopesAfterSelection(t *testing.T) {
	r, clk := newTestRecorder(t)
	receipt := Event{
		Kind: KindRequestStarted, Protocol: "plex", Method: "GET",
		Route:    "/video/:/transcode/universal/start.m3u8?X-Plex-Token=private-token",
		ViewerID: 7, DeviceKey: "tv", AttemptKey: "attempt-for-tv", Username: "private-user",
	}
	r.ObservePlayback(receipt)
	other := receipt
	other.DeviceKey = "phone"
	r.ObservePlayback(other)
	r.ObserveServerLog(LogRecord{Time: clk.t, Message: "stream release validation", Attrs: map[string]string{
		"phase": "verdict", "outcome": "failed", "duration": "1s", "release_ref": "private-release",
	}})
	clk.t = clk.t.Add(time.Second)
	v, err := r.Start("owner", StartIn{})
	if err != nil {
		t.Fatal(err)
	}
	if len(v.Observations) != 3 || !v.Observations[0].Uncorrelated {
		t.Fatalf("unexpected evidence before device selection: %+v", v.Observations)
	}

	// The original evidence survives rotation while the owner decides.
	clk.t = clk.t.Add(4 * time.Minute)
	r.expireLocked()
	v, err = r.SelectDevice("owner", v.ID, devicePublicID("tv"))
	if err != nil {
		t.Fatal(err)
	}
	if len(v.Observations) != 2 || v.Observations[0].Uncorrelated || !v.Observations[0].BeforeRecording ||
		v.Observations[1].Outcome != "failed" || !v.Observations[1].BeforeRecording {
		t.Fatalf("unexpected evidence after device selection: %+v", v.Observations)
	}

	result := receipt
	result.Kind, result.Status = KindRequest, 206
	r.Observe(result)
	c := r.captures[v.ID]
	events := c.evidenceCopy(c.started.Add(-requestHistoryWindow), clk.t)
	if len(events) != 3 || requestAttempt(events[0]) != requestAttempt(events[2]) || events[2].beforeRecording {
		t.Fatalf("result did not match its earlier receipt: %+v", events)
	}
	body, _, _ := eventsJSONL(events, [3]bool{}, v.ID, nil)
	if strings.Contains(body, "private-") || strings.Count(body, `"beforeRecording":true`) != 2 {
		t.Fatalf("incorrect journal: %s", body)
	}
}

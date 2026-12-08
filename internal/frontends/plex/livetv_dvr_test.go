package plex

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/frontend"
)

type dvrWireFixture struct {
	frontend.LiveTV
	frontend.LiveDVR
	denied    bool
	programme frontend.LiveTVProgramme
	job       frontend.LiveRecording
	rule      frontend.LiveRecordingRule
}

func (d *dvrWireFixture) LiveRecordAccess(_ context.Context, u *frontend.Viewer) error {
	if d.denied || !u.IsOwner {
		return frontend.ErrLiveRecordingNotAllowed
	}
	return nil
}

func (d *dvrWireFixture) LiveDVRDefaults(_ context.Context, _ *frontend.Viewer, _ *frontend.LiveRecordingOptions) (frontend.LiveRecordingOptions, error) {
	return frontend.LiveRecordingOptions{}, nil
}

func (d *dvrWireFixture) LiveDVRLibrary(context.Context, *frontend.Viewer, bool, bool) (core.LibraryID, error) {
	return 27, nil
}

func (d *dvrWireFixture) LiveRecordings(context.Context, *frontend.Viewer, time.Time, time.Time) ([]frontend.LiveRecording, []frontend.LiveRecordingRule, error) {
	var jobs []frontend.LiveRecording
	var rules []frontend.LiveRecordingRule
	if d.job.ID != "" {
		jobs = append(jobs, d.job)
	}
	if d.rule.ID != "" {
		rules = append(rules, d.rule)
	}
	return jobs, rules, nil
}

func (d *dvrWireFixture) CreateLiveSubscription(_ context.Context, _ *frontend.Viewer, id string, series bool, opts frontend.LiveRecordingOptions) (frontend.LiveRecording, frontend.LiveRecordingRule, bool, error) {
	if id != d.programme.ID {
		return frontend.LiveRecording{}, frontend.LiveRecordingRule{}, false, frontend.ErrNotFound
	}
	if series {
		created := d.rule.ID == ""
		d.rule = frontend.LiveRecordingRule{ID: "rule", ProgrammeID: id, Title: d.programme.Item.Title, Options: opts}
		return frontend.LiveRecording{}, d.rule, created, nil
	}
	created := d.job.ID == ""
	d.job = frontend.LiveRecording{ID: "job", ProgrammeID: id, ChannelID: d.programme.ChannelID,
		Title: d.programme.Item.Title, Start: d.programme.Start, End: d.programme.End, Status: "scheduled", Programme: d.programme, Options: opts}
	return d.job, frontend.LiveRecordingRule{}, created, nil
}

func (d *dvrWireFixture) UpdateLiveSubscription(_ context.Context, _ *frontend.Viewer, _ string, _ bool, opts frontend.LiveRecordingOptions) error {
	d.rule.Options = opts
	return nil
}

func (d *dvrWireFixture) DeleteLiveRecordingRule(context.Context, *frontend.Viewer, string) error {
	d.rule = frontend.LiveRecordingRule{}
	return nil
}

func TestLiveDVRSubscriptionWire(t *testing.T) {
	f, service, channel := liveFixture(t)
	ctx := t.Context()
	live := service.Frontend()
	rows, err := live.GuideForChannels(ctx, &frontend.Viewer{ID: 1, IsOwner: true}, fixedNow, fixedNow.Add(time.Minute), []string{channel.ID})
	if err != nil || len(rows) == 0 {
		t.Fatalf("guide: %v %v", rows, err)
	}
	d := &dvrWireFixture{LiveTV: live, programme: rows[0]}
	f.srv.setLiveTV(d)
	headers := map[string]string{"Accept": "application/json"}
	providers := func() string { return f.request(t, http.MethodGet, "/media/providers", headers).Body.String() }
	if !strings.Contains(providers(), `"flavor":"record"`) {
		t.Fatal("recording provider feature missing")
	}
	prefs := f.request(t, http.MethodPut, "/livetv/dvrs/1/prefs?startOffsetMinutes=2", headers)
	if prefs.Code != http.StatusOK || !strings.Contains(prefs.Body.String(), `"Dvr"`) {
		t.Fatalf("DVR preference write: %d %s", prefs.Code, prefs.Body)
	}
	const path = "/media/subscriptions"
	template := path + "/template?guid=" + url.QueryEscape("ether://livetv/"+rows[0].ID)
	resp := f.request(t, http.MethodGet, template, headers)
	if resp.Code != http.StatusOK {
		t.Fatalf("template: %d %s", resp.Code, resp.Body)
	}
	fr := f.request(t, http.MethodGet, template, map[string]string{"Accept": "application/json", "X-Plex-Language": "fr"})
	if fr.Code != http.StatusOK || !strings.Contains(fr.Body.String(), "Cet épisode") {
		t.Fatalf("French template: %d %s", fr.Code, fr.Body)
	}
	templates := decodeJSON(t, resp)["SubscriptionTemplate"].([]any)
	subscriptions := templates[0].(map[string]any)["MediaSubscription"].([]any)
	if len(subscriptions) != 2 {
		t.Fatalf("expected one episode and one series template: %s", resp.Body)
	}
	for _, raw := range subscriptions {
		sub := raw.(map[string]any)
		kind := int(sub["type"].(float64))
		if sub["targetLibrarySectionID"] != float64(27) || sub["Video"] == nil || sub["Setting"] == nil {
			t.Fatalf("template fields: %s", resp.Body)
		}
		create := path + "?targetLibrarySectionID=27&type=" + strconv.Itoa(kind) + "&" + sub["parameters"].(string)
		first := f.request(t, http.MethodPost, create, headers)
		retry := f.request(t, http.MethodPost, create, headers)
		if first.Code != http.StatusOK || retry.Code != http.StatusConflict {
			t.Fatalf("create/retry: %d %s / %d", first.Code, first.Body, retry.Code)
		}
	}
	rulePath := path + "/" + dvrSubscriptionKey("rule")
	updated := f.request(t, http.MethodPut, rulePath+"?prefs[onlyNewAirings]=1&prefs[autoDeletionItemPolicyUnwatchedLibrary]=3", headers)
	if updated.Code != http.StatusOK || d.rule.Options.NewOnly == nil || !*d.rule.Options.NewOnly || *d.rule.Options.KeepLatest != 3 {
		t.Fatalf("update: %d %s", updated.Code, updated.Body)
	}
	list := f.request(t, http.MethodGet, path, headers)
	if list.Code != http.StatusOK || len(decodeJSON(t, list)["MediaSubscription"].([]any)) != 2 {
		t.Fatalf("list: %d %s", list.Code, list.Body)
	}
	for _, accept := range []string{"application/json", "application/xml"} {
		scheduled := f.request(t, http.MethodGet, path+"/scheduled", map[string]string{"Accept": accept})
		if scheduled.Code != http.StatusOK || !strings.Contains(scheduled.Body.String(), "MediaGrabOperation") ||
			!strings.Contains(scheduled.Body.String(), "beginsAt") || !strings.Contains(scheduled.Body.String(), "scheduled") {
			t.Fatalf("%s schedule: %d %s", accept, scheduled.Code, scheduled.Body)
		}
	}
	d.denied = true
	if strings.Contains(providers(), `"flavor":"record"`) {
		t.Fatal("recording provider feature exposed without permission")
	}
	if deniedList := f.request(t, http.MethodGet, path, headers); deniedList.Code != http.StatusOK ||
		strings.Contains(deniedList.Body.String(), dvrSubscriptionKey("rule")) {
		t.Fatalf("shared rolling-subscription endpoint exposed a recording: %d %s", deniedList.Code, deniedList.Body)
	}
	for _, route := range []struct{ method, target string }{
		{http.MethodGet, template}, {http.MethodGet, path + "/scheduled"},
		{http.MethodPost, path}, {http.MethodGet, rulePath}, {http.MethodPut, rulePath},
		{http.MethodDelete, rulePath}, {http.MethodPost, path + "/process"},
		{http.MethodGet, "/livetv/dvrs/1/prefs"}, {http.MethodPut, "/livetv/dvrs/1/prefs"},
	} {
		if denied := f.request(t, route.method, route.target, headers); denied.Code != http.StatusForbidden {
			t.Errorf("%s %s without recording access: %d %s", route.method, route.target, denied.Code, denied.Body)
		}
	}
	d.denied = false
	if deleted := f.request(t, http.MethodDelete, rulePath, headers); deleted.Code != http.StatusOK || d.rule.ID != "" {
		t.Fatalf("delete: %d %s", deleted.Code, deleted.Body)
	}
}

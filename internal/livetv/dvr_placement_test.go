package livetv

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/livetv/dvr"
)

func TestDVRFollowsOneLineViewer(t *testing.T) {
	media, stream := strictMedia(t)
	mockDVRFreeSpace(t)
	p := newStrictProvider(t, stream, 1, http.StatusForbidden, 0)
	dir := t.TempDir()
	owner := &core.User{ID: 1, IsOwner: true, StreamLimit: 1}
	media.HTTPClient = p.Client()
	media.Clustered = func() bool { return true }
	media.Node = "gpu"
	media.DVR = func() DVRSettings { return DVRSettings{Dir: dir} }
	media.InputUser = func(context.Context) (*core.User, error) { return owner, nil }
	worker := testService(t, media)
	if _, err := worker.ImportSource(t.Context(), Source{ID: "p", Name: "P", LoginPool: true, MaxConnections: 1, Playlist: p.list(), TuneGapSeconds: -1}); err != nil {
		t.Fatal(err)
	}
	media.DB = worker.o.DB
	media.Node = "public"
	var preferred string
	media.DeferRecording = func(_ context.Context, channel string) bool { return preferred == channel }
	public := testService(t, media)
	ch := strictChannel(t, worker, "C1")
	info, err := worker.Tune(WithViewerRoute(t.Context(), ViewerRoute("gpu", "boot"), true, nil), owner, ch, strictCaps)
	if err != nil {
		t.Fatal(err)
	}
	defer worker.Stop(t.Context(), info.ID, owner)
	preferred = ch
	now := worker.o.Now()
	job := dvr.Job{ID: "job", UserID: owner.ID, Programme: dvr.Programme{ChannelID: ch, Start: now.Add(20 * time.Second), End: now.Add(time.Hour)}}
	if err := public.recorder.store.InsertJob(t.Context(), &job); err != nil {
		t.Fatal(err)
	}
	if wait := public.recorder.startDue(t.Context()); wait != 2*time.Second {
		t.Fatalf("wrong preference wait %v", wait)
	}
	if tag, _ := public.RecordingRoute(t.Context(), ch); tag != "" {
		t.Fatal("non-preferred worker claimed the job")
	}
	j, _, _, lease, err := worker.recorder.leaseJob(t.Context(), job.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer worker.recorder.store.ReleaseClaim(t.Context(), lease)
	if tag, _ := public.RecordingRoute(t.Context(), ch); tag != worker.RecorderTag() {
		t.Fatalf("worker not advertised after claim: %s", tag)
	}
	rec := &dvrRecorder{d: worker.recorder, job: j, userID: owner.ID, lease: lease}
	caps := dvrCaps
	caps.ClientID = "ether-dvr-job"
	here, err := worker.recorder.tune(context.WithValue(t.Context(), dvrTuneKey{}, rec), owner, ch, caps, caps.ClientID)
	if err != nil {
		t.Fatalf("recording could not join viewer: %v", err)
	}
	defer worker.Stop(t.Context(), here.ID, owner)
	rec.session.Store(&here.ID)
	if !worker.RecordingReady(ch) || !worker.Running(info.ID) {
		t.Error("recording and viewer do not share the input")
	}
}

func TestDVRPreferenceExpires(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	d := &dvrRuntime{s: &Service{o: Options{DeferRecording: func(context.Context, string) bool { return true }}}}
	job := dvr.Job{ID: "job", Status: dvr.JobScheduled, Programme: dvr.Programme{Start: now.Add(time.Second)}}
	if wait := d.giveRecorderTime(t.Context(), job, now); wait != time.Second {
		t.Errorf("last second: %v", wait)
	}
	if wait := d.giveRecorderTime(t.Context(), job, now.Add(time.Second)); wait > 0 {
		t.Error("waiting past start")
	}
	job.ID = "another"
	job.Programme.Start = now.Add(25 * time.Second)
	if wait := d.giveRecorderTime(t.Context(), job, now); wait != 2*time.Second {
		t.Errorf("before start: %v", wait)
	}
	if wait := d.giveRecorderTime(t.Context(), job, now.Add(2*time.Second)); wait > 0 {
		t.Error("waiting again for a dead worker")
	}
	job.Status = dvr.JobRecording
	if wait := d.giveRecorderTime(t.Context(), job, now); wait > 0 {
		t.Error("resumed job held back")
	}
}

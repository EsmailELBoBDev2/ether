package livetv

import (
	"context"
	"net/http"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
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
	media.RecordingTarget = func(_ context.Context, channel string, _ bool) string {
		if preferred == channel {
			return "gpu"
		}
		return ""
	}
	media.WakeRecording = func(context.Context, string) bool { return true }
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
	rec.publishSession(here.ID)
	if !worker.RecordingReady(ch) || !worker.Running(info.ID) {
		t.Error("recording and viewer do not share the input")
	}
}

func TestDVRPreferenceExpires(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	d := &dvrRuntime{s: &Service{o: Options{RecordingTarget: func(_ context.Context, _ string, inputOnly bool) string {
		if inputOnly {
			return ""
		}
		return "gpu"
	}, WakeRecording: func(context.Context, string) bool { return true }}}}
	job := dvr.Job{ID: "job", Status: dvr.JobScheduled, Programme: dvr.Programme{Start: now.Add(time.Second), End: now.Add(time.Hour)}}
	if wait := d.giveRecorderTime(t.Context(), job, now); wait != time.Second {
		t.Errorf("last second: %v", wait)
	}
	if wait := d.giveRecorderTime(t.Context(), job, now.Add(time.Second)); wait > 0 {
		t.Error("waiting past start")
	}
	job.ID = "immediate"
	if wait := d.giveRecorderTime(t.Context(), job, now.Add(time.Second)); wait > 0 {
		t.Error("Record Now waited for an idle card")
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

// A lone server can share the recording's input even in the gap between
// a successful tune and the recorder publishing its session ID.
func TestDVRViewerDuringStartup(t *testing.T) {
	media, stream := strictMedia(t)
	p := newStrictProvider(t, stream, 1, http.StatusForbidden, 0)
	dir := t.TempDir()
	owner := &core.User{ID: 1, IsOwner: true}
	media.DVR = func() DVRSettings { return DVRSettings{Dir: dir} }
	media.InputUser = func(context.Context) (*core.User, error) { return owner, nil }
	s := strictService(t, media, p, 1, false)
	ch := strictChannel(t, s, "C1")
	rec := &dvrRecorder{d: s.recorder, job: dvr.Job{ID: "job", Programme: dvr.Programme{ChannelID: ch}}, userID: owner.ID}
	caps := dvrCaps
	caps.ClientID = "ether-dvr-job"
	here, err := s.recorder.tune(context.WithValue(t.Context(), dvrTuneKey{}, rec), owner, ch, caps, caps.ClientID)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Stop(t.Context(), here.ID, owner)
	if s.RecordingReady(ch) {
		t.Fatal("recording already published")
	}
	info, err := s.Tune(t.Context(), owner, ch, strictCaps)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Stop(t.Context(), info.ID, owner); err != nil {
		t.Fatal(err)
	}
	// A routed viewer arrives in that same gap. Publication, even
	// after the private admission budget, wakes it on the first press.
	synctest.Test(t, func(t *testing.T) {
		waited := make(chan error, 1)
		go func() { waited <- s.WaitForRecording(t.Context(), ch) }()
		synctest.Wait()
		select {
		case err := <-waited:
			t.Fatalf("answered before the recording started: %v", err)
		default:
		}
		time.Sleep(3 * time.Second)
		rec.publishSession(here.ID)
		if err := <-waited; err != nil {
			t.Fatal(err)
		}
	})
	routed, err := s.Tune(WithViewerRoute(t.Context(), ViewerRoute("gpu", "boot"), true, nil), owner, ch, strictCaps)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Stop(t.Context(), routed.ID, owner)
	p.mu.Lock()
	defer p.mu.Unlock()
	if !s.Running(here.ID) || p.asked["/1.ts"] != 1 {
		t.Errorf("lost recording or opened a second input: %v", p.asked)
	}
}

func TestDVRWhereViewerWasSent(t *testing.T) {
	media, stream := strictMedia(t)
	mockDVRFreeSpace(t)
	for _, immediate := range []bool{true, false} {
		name := "slow preferred holds only line"
		if immediate {
			name = "record now while watching"
		}
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			p := newStrictProvider(t, stream, 1, http.StatusForbidden, 0)
			dir := t.TempDir()
			owner := &core.User{ID: 1, IsOwner: true, StreamLimit: 1}
			o := media
			o.HTTPClient = p.Client()
			o.Clustered = func() bool { return true }
			o.Node = "gpu"
			o.DVR = func() DVRSettings { return DVRSettings{Dir: dir} }
			o.InputUser = func(context.Context) (*core.User, error) { return owner, nil }
			worker := testService(t, o)
			o.DB = worker.o.DB
			o.Node = "public"
			o.RecordingTarget = func(_ context.Context, _ string, _ bool) string { return "gpu" }
			gate := make(chan struct{})
			release := sync.OnceFunc(func() { close(gate) })
			defer release()
			var wakes atomic.Int32
			o.WakeRecording = func(ctx context.Context, node string) bool {
				if wakes.Add(1) == 2 && !immediate {
					// The second wake follows the public server's failed
					// tune. Its exact lease must already be gone.
					jobs, err := worker.recorder.store.DueJobs(ctx, time.Now().Add(dvrStartEarly), 1)
					if err != nil || len(jobs) != 1 || jobs[0].Status != dvr.JobConflict {
						t.Errorf("handoff before release: %v %v", jobs, err)
					}
					release()
				}
				worker.WakeRecorder()
				return true
			}
			public := testService(t, o)
			// Gate only the GPU recorder's first storage pass, outside DB work.
			// Its viewer, provider and service stay up throughout.
			ready, ready2 := make(chan struct{}), make(chan struct{})
			worker.SetDVRRecordingsChanged(sync.OnceFunc(func() { close(ready); <-gate }))
			public.SetDVRRecordingsChanged(sync.OnceFunc(func() { close(ready2) }))
			if _, err := worker.ImportSource(ctx, Source{ID: "p", Name: "P", LoginPool: true, MaxConnections: 1, Playlist: p.list(), TuneGapSeconds: -1}); err != nil {
				t.Fatal(err)
			}
			public.LineupWritten(ctx)
			for _, c := range []chan struct{}{ready, ready2} {
				select {
				case <-c:
				case <-time.After(8 * time.Second):
					t.Fatal("DVR loop not running")
				}
			}
			ch := strictChannel(t, worker, "C1")
			info, err := worker.Tune(WithViewerRoute(ctx, ViewerRoute("gpu", "boot"), true, nil), owner, ch, strictCaps)
			if err != nil {
				t.Fatal(err)
			}
			defer worker.Stop(ctx, info.ID, owner)
			if immediate {
				release()
			}
			start := time.Now().Add(5 * time.Second)
			if immediate {
				start = time.Now().Add(-time.Second)
			}
			job := dvr.Job{ID: "job", UserID: owner.ID, Programme: dvr.Programme{ID: "fixture", Title: "Programme", ChannelID: ch, Start: start, End: start.Add(10 * time.Second)}}
			store := public.recorder.store
			if err := store.InsertJob(ctx, &job); err != nil {
				t.Fatal(err)
			}
			public.WakeRecorder()
			waitFor(t, "recording finalized", func() bool {
				j, err := store.Job(ctx, job.ID)
				if err != nil {
					t.Fatal(err)
				}
				return j.Status.Final()
			})
			if !immediate && wakes.Load() < 2 {
				t.Fatal("no wake after releasing the lease")
			}
			if !worker.Running(info.ID) {
				t.Fatal("running viewer lost")
			}
			recs, err := store.Recordings(ctx, owner.ID)
			if err != nil || len(recs) != 1 || recs[0].SizeBytes <= 0 {
				t.Fatalf("want one saved recording, got %v %v", recs, err)
			}
			st, err := os.Stat(recs[0].Path)
			if err != nil || st.Size() != recs[0].SizeBytes {
				t.Fatalf("file mismatch %v %v", st, err)
			}
			p.mu.Lock()
			defer p.mu.Unlock()
			if p.total != 1 || p.no != 0 {
				t.Errorf("opens=%d refused=%d", p.total, p.no)
			}
		})
	}
}

package livetv

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/livetv/dvr"
)

func TestDVRCappedSchedulerPreservesOrReclaimsSpace(t *testing.T) {
	mockDVRFreeSpace(t)
	const mib = 1 << 20
	for _, row := range []struct {
		name       string
		checkpoint int
		older      int
		piece      int
	}{
		{name: "takeover with no older file", checkpoint: 6 * mib, piece: mib},
		{name: "takeover preserves the older file", checkpoint: 4 * mib, older: 2 * mib, piece: mib},
		{name: "healthy high bitrate reclaims space", older: 4 * mib, piece: 2 * mib},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx := t.Context()
			dir := t.TempDir()
			now, advance := dvrTestClock()
			owner := &core.User{ID: 1, IsOwner: true}
			o := Options{Now: now, Clustered: func() bool { return true }, WorkAllowed: func() bool { return false },
				DVR:       func() DVRSettings { return DVRSettings{Dir: dir, MaxBytes: 10 * mib, Placed: true} },
				InputUser: func(context.Context) (*core.User, error) { return owner, nil }}
			peer := testService(t, o)
			o.DB = peer.o.DB
			first := testService(t, o)
			channel, err := peer.SaveChannel(ctx, Channel{ID: "cap-scheduler", Name: "Programme", Number: "1",
				Enabled: true, Kind: "iptv", StreamURL: "http://example.invalid/fixture"})
			if err != nil {
				t.Fatal(err)
			}
			start := now()
			job := dvr.Job{ID: "cap-scheduler", UserID: owner.ID, Programme: dvr.Programme{
				ID: "cap-scheduler", ChannelID: channel.ID, Title: "Programme", Start: start, End: start.Add(4 * time.Second),
			}}
			if row.checkpoint != 0 {
				job.Programme.Start = start.Add(-2 * time.Second)
			}
			if err := first.recorder.store.InsertJob(ctx, &job); err != nil {
				t.Fatal(err)
			}
			olderPath := filepath.Join(dir, "older.ts")
			if row.older != 0 {
				if err := os.WriteFile(olderPath, make([]byte, row.older), 0o600); err != nil {
					t.Fatal(err)
				}
				older := dvr.Recording{ID: "older", Path: olderPath, UserID: owner.ID, JobID: "older",
					Status: dvr.JobCompleted, SizeBytes: int64(row.older), Created: start.Add(-time.Hour)}
				if err := first.recorder.store.SaveRecording(ctx, &older); err != nil {
					t.Fatal(err)
				}
			}
			want := bytes.Repeat([]byte("p"), row.checkpoint)
			if row.checkpoint != 0 {
				r := &dvrRecorder{d: first.recorder, job: job}
				release := claimDVRFixture(t, r)
				rec, file, err := r.open(ctx)
				if err != nil || file == nil {
					t.Fatalf("open initial recording: %v", err)
				}
				progress := dvrProgress{bytes: int64(len(want)), duration: 2 * time.Second,
					capture: dvr.CaptureProgress{End: start, Coverage: 2 * time.Second, Target: time.Second}}
				if _, err := r.writeProgress(ctx, file, &rec, progress, 0, want); err != nil {
					t.Fatal(err)
				}
				if _, err := file.Write(bytes.Repeat([]byte("!"), mib)); err != nil {
					t.Fatal(err)
				}
				file.Close()
				release()
			}
			tl := newOwnedTimeline("capped recording", peer.logger(), now, 0, nil)
			tl.target, tl.lastPDT = time.Second, start
			for i := range 4 {
				data := bytes.Repeat([]byte{byte('a' + i)}, row.piece)
				tl.publishLocked(&ownedSegment{data: data, dur: time.Second, ext: "ts"}, start.Add(time.Duration(i+1)*time.Second))
				want = append(want, data...)
			}
			peer.recorder.tune = func(ctx context.Context, _ *core.User, _ string, caps core.ClientCaps, _ string) (SessionInfo, error) {
				peer.recorder.mu.Lock()
				peer.recorder.active[job.ID].waitFor = advance
				peer.recorder.mu.Unlock()
				ss := &session{info: SessionInfo{ID: job.ID, Channel: channel, UserID: owner.ID, StartedAt: now()},
					ctx: ctx, user: *owner, caps: caps, ready: true, last: now(), owned: &ownedLease{tl: tl, release: func() {}}}
				peer.mu.Lock()
				peer.sessions[job.ID] = ss
				peer.mu.Unlock()
				return ss.info, nil
			}
			peer.recorder.startJob(ctx, job.ID)
			for deadline := time.Now().Add(8 * time.Second); ; {
				peer.recorder.mu.Lock()
				active := peer.recorder.active[job.ID] != nil
				peer.recorder.mu.Unlock()
				if !active {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("the scheduled attempt did not finish")
				}
				time.Sleep(10 * time.Millisecond)
			}
			got, jobErr := peer.recorder.store.Job(ctx, job.ID)
			rec, recErr := peer.recorder.store.RecordingForJob(ctx, job.ID)
			data, fileErr := os.ReadFile(rec.Path)
			if jobErr != nil || recErr != nil || fileErr != nil || got.Status != dvr.JobCompleted ||
				!bytes.Equal(data, want) || rec.SizeBytes != int64(len(want)) {
				t.Errorf("scheduled recording %s (%s), file %d, checkpoint %d, expected %d, errors %v, %v, %v",
					got.Status, got.Reason, len(data), rec.SizeBytes, len(want), jobErr, recErr, fileErr)
			}
			if row.older != 0 {
				_, err := os.Stat(olderPath)
				if row.checkpoint != 0 && err != nil || row.checkpoint == 0 && !os.IsNotExist(err) {
					t.Errorf("older file after capped recording: %v", err)
				}
			}
		})
	}
}

func TestDVROrphanDoesNotPublishHLSInitWithoutMedia(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	now, _ := dvrTestClock()
	s := testService(t, Options{Now: now, Clustered: func() bool { return true },
		DVR: func() DVRSettings { return DVRSettings{Dir: dir, MaxBytes: 30 << 20, Placed: true} }})
	job := dvr.Job{ID: "orphan-init", UserID: 1, Programme: dvr.Programme{
		ID: "orphan-init", ChannelID: "fixture", Title: "Programme", Start: now().Add(-10 * time.Second), End: now().Add(-time.Second),
	}}
	if err := s.recorder.store.InsertJob(ctx, &job); err != nil {
		t.Fatal(err)
	}
	r := &dvrRecorder{d: s.recorder, job: job}
	release := claimDVRFixture(t, r)
	rec, file, err := r.open(ctx)
	if err != nil || file == nil {
		t.Fatalf("open orphaned recording: %v", err)
	}
	init := []byte("\x00\x00\x00\x10ftypiso5\x00\x00\x00\x00")
	sum := sha256.Sum256(init)
	rec.MediaPrefix = &dvr.MediaPrefix{Size: len(init), Hash: hex.EncodeToString(sum[:])}
	if err := r.d.store.WithLease(ctx, r.lease, 0, func(tx dvr.LeaseTx) error {
		return tx.SaveRecording(&rec)
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := file.Write(init); err != nil {
		t.Fatal(err)
	}
	file.Close()
	release()
	s.recorder.startJob(ctx, job.ID)
	saved, err := s.recorder.store.Job(ctx, job.ID)
	if err != nil || saved.Status != dvr.JobFailed {
		t.Errorf("init-only job: %s, %v", saved.Status, err)
	}
	if _, err := s.recorder.store.RecordingForJob(ctx, job.ID); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("init-only recording still exists: %v", err)
	}
	for _, path := range []string{rec.Path, rec.Path + dvrPartialSuffix} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("init-only file still exists: %v", err)
		}
	}
}

func TestDVRReclaimStopsAfterCancellation(t *testing.T) {
	mockDVRFreeSpace(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	dir := t.TempDir()
	s := testService(t, Options{DVR: func() DVRSettings { return DVRSettings{Dir: dir, MaxBytes: 10} }})
	for _, id := range []string{"first", "second"} {
		path := filepath.Join(dir, id+".ts")
		if err := os.WriteFile(path, make([]byte, 4), 0o600); err != nil {
			t.Fatal(err)
		}
		rec := dvr.Recording{ID: id, Path: path, JobID: id, UserID: 1, Status: dvr.JobCompleted, SizeBytes: 4}
		if err := s.recorder.store.SaveRecording(ctx, &rec); err != nil {
			t.Fatal(err)
		}
	}
	watchChecks := 0
	s.SetDVRWatched(func(dvr.Recording) (bool, time.Time) {
		watchChecks++
		cancel()
		return true, time.Time{}
	})
	if err := s.recorder.reclaimDVRAppendSpace(ctx, 6); !errors.Is(err, context.Canceled) || watchChecks != 1 {
		t.Fatalf("cleanup after cancellation: %v, checked %d recordings", err, watchChecks)
	}
}

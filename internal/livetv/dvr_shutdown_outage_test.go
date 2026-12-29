package livetv

import (
	"context"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/livetv/dvr"
	"github.com/braedonsaunders/ether/internal/store"
)

func TestDVRSharedAppendReturnsWhenDatabaseSilentAtShutdown(t *testing.T) {
	rawURL := os.Getenv(store.TestPostgresEnv)
	if rawURL == "" {
		t.Skip("requires PostgreSQL")
	}
	ctx := t.Context()
	wire, proxy := newDVRDatabaseWire(t, rawURL)
	db, err := store.OpenTestPostgres(ctx, proxy)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	defer wire.switchTo("")
	dir := t.TempDir()
	s := testService(t, Options{DB: db, Clustered: func() bool { return true }, DVR: func() DVRSettings { return DVRSettings{Dir: dir} }})
	start := time.Now()
	job := dvr.Job{ID: "stop-on-silent-connection", UserID: 1, Programme: dvr.Programme{
		ID: "fixture", ChannelID: "fixture", Title: "Programme", Start: start, End: start.Add(time.Minute),
	}}
	if err := s.recorder.store.InsertJob(ctx, &job); err != nil {
		t.Fatal(err)
	}
	r := &dvrRecorder{d: s.recorder, job: job}
	defer claimDVRFixture(t, r)()
	defer wire.switchTo("")
	recording, file, err := r.open(ctx)
	if err != nil || file == nil {
		t.Fatalf("opening initial recording: %v", err)
	}
	defer file.Close()
	var before, after int64
	if err := db.QueryRowContext(ctx, "SELECT until_ms FROM livetv_dvr_leases WHERE job_id=?", job.ID).Scan(&before); err != nil {
		t.Fatal(err)
	}
	time.Sleep(20 * time.Millisecond)
	first := []byte("first|")
	progress := dvrProgress{bytes: int64(len(first)), duration: time.Second, capture: dvr.CaptureProgress{End: start.Add(time.Second)}}
	if _, err := r.writeProgress(ctx, file, &recording, progress, 0, first); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRowContext(ctx, "SELECT until_ms FROM livetv_dvr_leases WHERE job_id=?", job.ID).Scan(&after); err != nil || after <= before {
		t.Fatalf("the piece did not renew its lease: before %d, after %d, err %v", before, after, err)
	}
	// Start with a new TCP connection that the proxy accepts and holds.
	// A cached connection would just fail immediately when the wire cuts it.
	db.SetMaxIdleConns(0)
	wire.switchTo("silent")
	parent, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan error, 1)
	next := progress
	next.bytes += int64(len("second|"))
	go func() {
		_, err := r.writeProgress(parent, file, &recording, next, progress.bytes, []byte("second|"))
		done <- err
	}()
	time.Sleep(100 * time.Millisecond)
	cancel()
	select {
	case err := <-done:
		if !dvrDatabaseError(err) {
			t.Errorf("silent shared append returned %v, want database timeout", err)
		}
	case <-time.After(5 * time.Second):
		wire.switchTo("")
		<-done
		t.Fatal("shared append held the recorder open during shutdown")
	}
	got, err := os.ReadFile(recording.Path + dvrPartialSuffix)
	if err != nil || string(got) != string(first) {
		t.Fatalf("shared file changed before the lease was confirmed: %q, %v", got, err)
	}

	t.Run("timeout after the file write", func(t *testing.T) {
		wire.switchTo("")
		db.SetMaxIdleConns(2)
		// Delay COMMIT only after a complete piece is on disk.
		_, err := db.ExecContext(ctx, `
CREATE SEQUENCE dvr_slow_commit;
CREATE FUNCTION dvr_test_slow_commit() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  IF nextval('dvr_slow_commit') = 1 THEN PERFORM pg_sleep(5); END IF;
  RETURN NEW;
END; $$;
CREATE CONSTRAINT TRIGGER dvr_test_slow_commit AFTER UPDATE ON livetv_dvr_recordings
DEFERRABLE INITIALLY DEFERRED FOR EACH ROW
WHEN (NEW.size_bytes > OLD.size_bytes)
EXECUTE FUNCTION dvr_test_slow_commit();`)
		if err != nil {
			t.Fatal(err)
		}
		if err := r.appendWithLease(ctx, file, &recording, progress, next, nil, []byte("second|")); err != nil || !r.databaseAway() {
			t.Fatalf("did not keep the appended bytes for another checkpoint: %v", err)
		}
		stat, err := file.Stat()
		if err != nil || stat.Size() != next.bytes || recording.SizeBytes != progress.bytes {
			t.Fatalf("timed-out COMMIT: file %v, checkpoint %d, err %v", stat, recording.SizeBytes, err)
		}
		if err := r.saveOfflineProgress(ctx, &core.User{ID: 1, IsOwner: true}, file, &recording, next); err != nil {
			t.Fatal(err)
		}
		got, err := os.ReadFile(recording.Path + dvrPartialSuffix)
		if err != nil || string(got) != "first|second|" || recording.SizeBytes != next.bytes {
			t.Fatalf("recovered checkpoint: %q, %d bytes, err %v", got, recording.SizeBytes, err)
		}
	})
	t.Run("finish with a silent database", func(t *testing.T) {
		if err := file.Close(); err != nil {
			t.Fatal(err)
		}
		db.SetMaxIdleConns(0)
		wire.switchTo("silent")
		defer wire.switchTo("")
		started := time.Now()
		r.finish(parent, recording, next, &core.User{ID: 1, IsOwner: true})
		if elapsed := time.Since(started); elapsed > 5*time.Second {
			t.Fatalf("finish waited %s for the silent database", elapsed)
		}
		if _, err := os.Stat(recording.Path); !os.IsNotExist(err) {
			t.Fatalf("finish published without its lease: %v", err)
		}
		got, err := os.ReadFile(recording.Path + dvrPartialSuffix)
		if err != nil || string(got) != "first|second|" {
			t.Fatalf("finish changed the saved partial: %q, %v", got, err)
		}
	})
}

func TestDVRClusterKeepsBatchWhenCommitReplyIsLost(t *testing.T) {
	rawURL := os.Getenv(store.TestPostgresEnv)
	if rawURL == "" {
		t.Skip("requires PostgreSQL")
	}
	ctx := t.Context()
	var drop atomic.Bool
	wire, proxy := newDVRDatabaseWire(t, rawURL, &drop)
	db, err := store.OpenTestPostgres(ctx, proxy)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	peer := dvr.NewStore(dvrOutagePeerPool(t, db, rawURL), time.Now)
	dir := t.TempDir()
	s := testService(t, Options{DB: db, Clustered: func() bool { return true }, DVR: func() DVRSettings { return DVRSettings{Dir: dir} }})
	now := time.Now()
	job := dvr.Job{ID: "commit-answer-lost", UserID: 1, Programme: dvr.Programme{
		ID: "fixture", ChannelID: "fixture", Title: "Programme", Start: now, End: now.Add(time.Minute),
	}}
	if err := s.recorder.store.InsertJob(ctx, &job); err != nil {
		t.Fatal(err)
	}
	r := &dvrRecorder{d: s.recorder, job: job}
	defer claimDVRFixture(t, r)()
	defer wire.switchTo("")
	rec, file, err := r.open(ctx)
	if err != nil || file == nil {
		t.Fatalf("open recording: %v", err)
	}
	defer file.Close()
	first := dvrProgress{bytes: 6, duration: 2 * time.Second, capture: dvr.CaptureProgress{End: now.Add(2 * time.Second)}}
	if _, err := r.writeProgress(ctx, file, &rec, first, 0, []byte("first|")); err != nil {
		t.Fatal(err)
	}
	r.beginOutage()
	next := first
	next.bytes += int64(len("second|third|"))
	next.duration += 4 * time.Second
	next.capture.End = next.capture.End.Add(4 * time.Second)
	if err := r.bufferPieces(first, nil, []byte("second|")); err != nil {
		t.Fatal(err)
	}
	if err := r.bufferPieces(first, nil, []byte("third|")); err != nil {
		t.Fatal(err)
	}
	owner := &core.User{ID: 1, IsOwner: true}
	drop.Store(true)
	if err := r.saveOfflineProgress(ctx, owner, file, &rec, next); !dvrDatabaseError(err) || drop.Load() || r.buffer.bytes != 0 {
		t.Fatalf("lost reply did not preserve one append: %v, reply still armed %v, buffered %d", err, drop.Load(), r.buffer.bytes)
	}
	saved, err := peer.RecordingForJob(ctx, job.ID)
	if err != nil || saved.SizeBytes != next.bytes || saved.Capture == nil || !saved.Capture.End.Equal(next.capture.End) {
		t.Fatalf("a separate connection did not see the committed checkpoint: %+v, %v", saved, err)
	}
	if err := r.saveOfflineProgress(ctx, owner, file, &rec, next); err != nil || r.retryRelease || r.databaseAway() {
		t.Fatalf("recovery did not reconcile the checkpoint: %v, retry release %v", err, r.retryRelease)
	}
	got, err := os.ReadFile(rec.Path + dvrPartialSuffix)
	if err != nil || string(got) != "first|second|third|" || rec.SizeBytes != next.bytes {
		t.Fatalf("recovered file: %q, checkpoint %d, %v", got, rec.SizeBytes, err)
	}
}

func TestDVRShutdownDuringAccountLookupDoesNotRenew(t *testing.T) {
	rawURL := os.Getenv(store.TestPostgresEnv)
	if rawURL == "" {
		t.Skip("requires PostgreSQL")
	}
	ctx := t.Context()
	wire, proxy := newDVRDatabaseWire(t, rawURL)
	db, err := store.OpenTestPostgres(ctx, proxy)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	run, cancel := context.WithCancel(ctx)
	defer cancel()
	dir, now := t.TempDir(), time.Now()
	s := testService(t, Options{DB: db, DVR: func() DVRSettings { return DVRSettings{Dir: dir} },
		InputUser: func(ctx context.Context) (*core.User, error) {
			wire.switchTo("silent")
			cancel()
			return nil, ctx.Err()
		}})
	job := dvr.Job{ID: "shutdown-during-account", UserID: 1, Programme: dvr.Programme{
		ID: "fixture", ChannelID: "fixture", Title: "Programme", Start: now, End: now.Add(time.Minute),
	}}
	if err := s.recorder.store.InsertJob(ctx, &job); err != nil {
		t.Fatal(err)
	}
	r := &dvrRecorder{d: s.recorder, job: job}
	defer claimDVRFixture(t, r)()
	defer wire.switchTo("")
	db.SetMaxIdleConns(0)
	done := make(chan struct{})
	go func() { defer close(done); r.run(run) }()
	select {
	case <-done:
	case <-time.After(4 * time.Second):
		wire.switchTo("")
		<-done
		t.Fatal("shutdown renewed the lease against a silent database after cancelling the account lookup")
	}
	wire.switchTo("")
	saved, err := s.recorder.store.Job(ctx, job.ID)
	if err != nil || !saved.Status.Pending() {
		t.Fatalf("shutdown changed the scheduled recording: %s, %v", saved.Status, err)
	}
}

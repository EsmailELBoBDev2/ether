package livetv

import (
	"context"
	"os"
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
}

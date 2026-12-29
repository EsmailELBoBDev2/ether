package livetv

import (
	"errors"
	"os"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/livetv/dvr"
	"github.com/braedonsaunders/ether/internal/store"
)

type takeoverDuringDVRAppend struct {
	*os.File
	once       func()
	writeError bool
}

func (f *takeoverDuringDVRAppend) Write(p []byte) (int, error) {
	n, err := f.File.Write(p)
	if f.once != nil && err == nil {
		takeover := f.once
		f.once = nil
		takeover()
		if f.writeError {
			err = &os.PathError{Op: "write", Path: f.Name(), Err: errors.New("late volume error")}
		}
	}
	return n, err
}

func TestDVRLateBufferedWriterLosesItsDatabaseSession(t *testing.T) {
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
	t.Cleanup(func() { db.Close() })
	peerDB := dvrOutagePeerPool(t, db, rawURL)
	for _, row := range []struct {
		name       string
		writeError bool
	}{
		{name: "next buffered write"},
		{name: "truncate after the late write reports an error", writeError: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			now, advance := dvrTestClock()
			start, dir := now(), t.TempDir()
			opts := Options{DB: db, Now: now, Clustered: func() bool { return true },
				DVR: func() DVRSettings { return DVRSettings{Dir: dir, Placed: true} }}
			first := testService(t, opts)
			opts.DB = peerDB
			peer := testService(t, opts)
			job := dvr.Job{ID: row.name, UserID: 1, Programme: dvr.Programme{
				ID: row.name, ChannelID: "fixture", Title: "Programme", Start: start, End: start.Add(5 * time.Minute),
			}}
			if err := first.recorder.store.InsertJob(ctx, &job); err != nil {
				t.Fatal(err)
			}
			old := &dvrRecorder{d: first.recorder, job: job}
			defer claimDVRFixture(t, old)()
			defer wire.switchTo("")
			rec, file, err := old.open(ctx)
			if err != nil || file == nil {
				t.Fatalf("open old recording: %v", err)
			}
			defer file.Close()
			old.leaseSent = now()
			progress := dvrProgress{bytes: 6, duration: 2 * time.Second, capture: dvr.CaptureProgress{End: start.Add(2 * time.Second)}}
			if _, err := old.writeProgress(ctx, file, &rec, progress, 0, []byte("first|")); err != nil {
				t.Fatal(err)
			}
			batch := progress
			batch.bytes += int64(len("stale-one|stale-two|"))
			old.buffer.until = now().Add(dvrBufferFor)
			wrapped := &takeoverDuringDVRAppend{File: file, writeError: row.writeError}
			wrapped.once = func() {
				// The first stale piece was appended with a locked row. Cut
				// that very SQL session and roll the tentative renewal back.
				wire.switchTo("refused")
				advance(ctx, dvrLeaseFor+time.Second)
				if _, err := peerDB.ExecContext(ctx, "UPDATE livetv_dvr_leases SET until_ms=1 WHERE job_id=?", job.ID); err != nil {
					t.Fatal(err)
				}
				next := &dvrRecorder{d: peer.recorder, job: job, leaseSent: now()}
				defer claimDVRFixture(t, next)()
				recording, file, err := next.open(ctx)
				if err != nil || file == nil || recording.Path != rec.Path || recording.SizeBytes != progress.bytes {
					t.Fatalf("successor did not reopen the checkpoint: %v, %v", recording, err)
				}
				defer file.Close()
				tail := []byte("peer|")
				nextProgress := progress
				nextProgress.bytes += int64(len(tail))
				if _, err := next.writeProgress(ctx, file, &recording, nextProgress, progress.bytes, tail); err != nil {
					t.Fatal(err)
				}
			}
			_, err = old.writeProgress(ctx, wrapped, &rec, batch, progress.bytes, []byte("stale-one|"), []byte("stale-two|"))
			got, readErr := os.ReadFile(rec.Path + dvrPartialSuffix)
			if !errors.Is(err, dvr.ErrLeaseLost) || readErr != nil || string(got) != "first|peer|" {
				t.Fatalf("former writer touched the successor's file: %q, append %v, read %v", got, err, readErr)
			}
		})
	}
}

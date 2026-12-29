package livetv

import (
	"errors"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/livetv/dvr"
	"github.com/braedonsaunders/ether/internal/store"
)

func TestDVRSharedFlushesUseOneStorageBudget(t *testing.T) {
	for _, row := range []struct {
		name    string
		limit   int64
		free    int64
		wantErr error
	}{
		{name: "volume floor", free: dvrDiskFloor + 10, wantErr: syscall.ENOSPC},
		{name: "recordings folder", limit: 100, free: dvrDiskFloor + 100, wantErr: errDVRFolderFull},
	} {
		t.Run(row.name, func(t *testing.T) {
			dir := t.TempDir()
			previous := dvrDiskUsage
			free := row.free
			dvrDiskUsage = func(string) (int64, int64, error) { return dvrDiskFloor * 2, free, nil }
			defer func() { dvrDiskUsage = previous }()
			s := testService(t, Options{DVR: func() DVRSettings { return DVRSettings{Dir: dir, MaxBytes: row.limit} }})
			s.recorder.appendBudget.used = 90
			s.recorder.appendBudget.known = true
			a, b := filepath.Join(dir, "first.ts"), filepath.Join(dir, "second.ts")
			finish, err := s.recorder.reserveDVRAppend(a, 6, true)
			if err != nil {
				t.Fatal(err)
			}
			if release, err := s.recorder.reserveDVRAppend(b, 5, true); !errors.Is(err, row.wantErr) {
				if release != nil {
					release(0, false)
				}
				t.Fatalf("another flush spent the same space: %v", err)
			}
			// The first write used only four bytes. Releasing its
			// reservation makes the remaining six available.
			free -= 4
			finish(4, true)
			release, err := s.recorder.reserveDVRAppend(b, 6, true)
			if err != nil {
				t.Fatalf("the next flush could not use the remaining space: %v", err)
			}
			release(0, false)
		})
	}
}

type dvrBudgetFixtureFile struct {
	*os.File
	before func()
	free   *atomic.Int64
}

func (f *dvrBudgetFixtureFile) Write(p []byte) (int, error) {
	if f.before != nil {
		f.before()
	}
	n, err := f.File.Write(p)
	f.free.Add(-int64(n))
	return n, err
}

func TestDVRTwoNodesUseOneVolumeReserveWhenFlushing(t *testing.T) {
	rawURL := os.Getenv(store.TestPostgresEnv)
	if rawURL == "" {
		t.Skip("requires PostgreSQL")
	}
	ctx := t.Context()
	db, err := store.OpenTestPostgres(ctx, rawURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	peerDB := dvrOutagePeerPool(t, db, rawURL)
	previous := dvrDiskUsage
	var free atomic.Int64
	free.Store(dvrDiskFloor + 10<<20)
	dvrDiskUsage = func(string) (int64, int64, error) { return dvrDiskFloor * 2, free.Load(), nil }
	defer func() { dvrDiskUsage = previous }()
	dir, now := t.TempDir(), time.Now()
	type writer struct {
		*dvrRecorder
		file         *os.File
		rec          dvr.Recording
		prog         dvrProgress
		releaseClaim func()
	}
	opts := Options{DB: db, Clustered: func() bool { return true },
		DVR: func() DVRSettings { return DVRSettings{Dir: dir, Placed: true} }}
	a := testService(t, opts)
	opts.DB = peerDB
	b := testService(t, opts)
	makeWriter := func(node *Service, id string) writer {
		t.Helper()
		job := dvr.Job{ID: id, UserID: 1, Programme: dvr.Programme{
			ID: id, ChannelID: "fixture", Title: "Programme", Start: now, End: now.Add(time.Minute),
		}}
		if err := node.recorder.store.InsertJob(ctx, &job); err != nil {
			t.Fatal(err)
		}
		r := &dvrRecorder{d: node.recorder, job: job}
		releaseClaim := claimDVRFixture(t, r)
		rec, file, err := r.open(ctx)
		if err != nil || file == nil {
			t.Fatalf("open recording: %v", err)
		}
		t.Cleanup(func() { file.Close() })
		first := dvrProgress{bytes: 6, duration: 2 * time.Second,
			capture: dvr.CaptureProgress{End: now.Add(2 * time.Second)}}
		if _, err := r.writeProgress(ctx, file, &rec, first, 0, []byte("first|")); err != nil {
			t.Fatal(err)
		}
		r.beginOutage()
		next := first
		next.bytes += 6 << 20
		if err := r.bufferPieces(first, nil, make([]byte, 6<<20)); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(r.releaseBufferedPieces)
		return writer{dvrRecorder: r, file: file, rec: rec, prog: next, releaseClaim: releaseClaim}
	}
	first := makeWriter(a, "first-node")
	defer first.releaseClaim()
	second := makeWriter(b, "second-node")
	defer second.releaseClaim()
	owner := &core.User{ID: 1, IsOwner: true}
	started, proceed := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(proceed) })
	defer unblock()
	current := &dvrBudgetFixtureFile{File: first.file, free: &free, before: sync.OnceFunc(func() {
		close(started)
		<-proceed
	})}
	firstDone, secondDone := make(chan error, 1), make(chan error, 1)
	go func() { firstDone <- first.saveOfflineProgress(ctx, owner, current, &first.rec, first.prog) }()
	select {
	case <-started:
	case err := <-firstDone:
		t.Fatalf("first node could not reserve the volume: %v", err)
	case <-time.After(5 * time.Second):
		unblock()
		<-firstDone
		t.Fatal("first node did not reach its file write")
	}
	other := &dvrBudgetFixtureFile{File: second.file, free: &free}
	go func() { secondDone <- second.saveOfflineProgress(ctx, owner, other, &second.rec, second.prog) }()
	var errSecond error
	finishedEarly := false
	select {
	case errSecond = <-secondDone:
		finishedEarly = true
	case <-time.After(250 * time.Millisecond):
	}
	unblock()
	if err := <-firstDone; err != nil {
		t.Errorf("first node could not flush its reserved bytes: %v", err)
	}
	if !finishedEarly {
		errSecond = <-secondDone
	}
	if !errors.Is(errSecond, syscall.ENOSPC) || free.Load() < dvrDiskFloor {
		t.Fatalf("two nodes spent one volume reserve: second error %v, remaining above floor %d", errSecond, free.Load()-dvrDiskFloor)
	}
}

package livetv

import (
	"bytes"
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
			first, second := dvr.Recording{ID: "first", Path: a}, dvr.Recording{ID: "second", Path: b}
			finish, err := s.recorder.reserveDVRAppend(first, 6, true)
			if err != nil {
				t.Fatal(err)
			}
			if release, err := s.recorder.reserveDVRAppend(second, 5, true); !errors.Is(err, row.wantErr) {
				if release != nil {
					release(0)
				}
				t.Fatalf("another flush spent the same space: %v", err)
			}
			// The first write used only four bytes. Releasing its
			// reservation makes the remaining six available.
			free -= 4
			finish(4)
			release, err := s.recorder.reserveDVRAppend(second, 6, true)
			if err != nil {
				t.Fatalf("the next flush could not use the remaining space: %v", err)
			}
			release(0)
		})
	}
}

type dvrBudgetFixtureFile struct {
	*os.File
	before func()
	after  func()
	free   *atomic.Int64
}

func (f *dvrBudgetFixtureFile) Write(p []byte) (int, error) {
	if f.before != nil {
		f.before()
	}
	n, err := f.File.Write(p)
	f.free.Add(-int64(n))
	if f.after != nil {
		f.after()
	}
	return n, err
}

func (f *dvrBudgetFixtureFile) Truncate(size int64) error {
	info, err := f.File.Stat()
	if err != nil {
		return err
	}
	if err := f.File.Truncate(size); err != nil {
		return err
	}
	f.free.Add(info.Size() - size)
	return nil
}

func TestDVRTwoNodesUseOneVolumeReserveWhenFlushing(t *testing.T) {
	for _, row := range []struct {
		name                         string
		folder, cutSession, shutdown bool
	}{
		{name: "volume reserve"},
		{name: "recordings folder cap", folder: true},
		{name: "session cut between pieces", cutSession: true},
		{name: "session cut before shutdown flush", cutSession: true, shutdown: true},
		{name: "folder recount after session cut", folder: true, cutSession: true},
	} {
		t.Run(row.name, func(t *testing.T) { testTwoDVRFlushes(t, row.folder, row.cutSession, row.shutdown) })
	}
}

func testTwoDVRFlushes(t *testing.T, folder, cutSession, shutdown bool) {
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
	previous := dvrDiskUsage
	var free atomic.Int64
	free.Store(dvrDiskFloor + 10<<20)
	var limit int64
	if folder {
		free.Store(dvrDiskFloor + 100<<20)
		limit = 10<<20 + 12
	}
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
		DVR: func() DVRSettings { return DVRSettings{Dir: dir, Placed: true, MaxBytes: limit} }}
	a := testService(t, opts)
	opts.DB = peerDB
	b := testService(t, opts)
	makeWriter := func(node *Service, id string, parts ...int) writer {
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
		for i, size := range parts {
			next.bytes += int64(size)
			if err := r.bufferPieces(first, nil, bytes.Repeat([]byte{byte('A' + i)}, size)); err != nil {
				t.Fatal(err)
			}
		}
		t.Cleanup(r.releaseBufferedPieces)
		return writer{dvrRecorder: r, file: file, rec: rec, prog: next, releaseClaim: releaseClaim}
	}
	firstParts := []int{6 << 20}
	if cutSession {
		firstParts = []int{1 << 20, 5 << 20}
		if folder {
			firstParts = []int{5 << 20, 1 << 20}
		}
	}
	first := makeWriter(a, "first-node", firstParts...)
	defer first.releaseClaim()
	defer wire.switchTo("")
	second := makeWriter(b, "second-node", 6<<20)
	defer second.releaseClaim()
	if folder {
		for _, node := range []*Service{a, b} {
			if space, err := node.recorder.cleanStorage(ctx, 0); err != nil || space.Used != 12 {
				t.Fatalf("starting folder count: %d, %v", space.Used, err)
			}
		}
	}
	owner := &core.User{ID: 1, IsOwner: true}
	started, proceed := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(proceed) })
	defer unblock()
	pause := sync.OnceFunc(func() {
		close(started)
		<-proceed
	})
	current := &dvrBudgetFixtureFile{File: first.file, free: &free, before: pause}
	if cutSession {
		current.before, current.after = nil, pause
	}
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
	if cutSession {
		wire.switchTo("refused")
	}
	other := &dvrBudgetFixtureFile{File: second.file, free: &free}
	go func() { secondDone <- second.saveOfflineProgress(ctx, owner, other, &second.rec, second.prog) }()
	var errSecond error
	if cutSession {
		select {
		case errSecond = <-secondDone:
		case <-time.After(4 * time.Second):
			unblock()
			<-firstDone
			<-secondDone
			t.Fatal("the peer could not obtain the volume lock after the wire cut")
		}
		unblock()
		errFirst := <-firstDone
		if !folder && (errFirst == nil || errSecond != nil || free.Load() != dvrDiskFloor+3<<20) {
			t.Fatalf("a writer continued after losing its volume lock: first %v, second %v, remaining %d",
				errFirst, errSecond, free.Load()-dvrDiskFloor)
		}
		firstSize, firstStatErr := first.file.Stat()
		secondSize, secondStatErr := second.file.Stat()
		if firstStatErr != nil || secondStatErr != nil {
			t.Fatalf("reading partial sizes: %v, %v", firstStatErr, secondStatErr)
		}
		if folder && (errFirst == nil || !errors.Is(errSecond, errDVRFolderFull) || firstSize.Size()+secondSize.Size() > limit) {
			t.Errorf("a peer spent room occupied by an unsaved piece: first %d, second %d, cap %d, errors %v and %v",
				firstSize.Size(), secondSize.Size(), limit, errFirst, errSecond)
		}
		wire.switchTo("")
		if folder {
			// The peer reopens the same job, trims its tail, and stops
			// without writing or keeping a lease. A's recount must use
			// the bytes that remain on disk.
			first.releaseClaim()
			peer := &dvrRecorder{d: b.recorder, job: first.job}
			release := claimDVRFixture(t, peer)
			_, file, err := peer.open(ctx)
			if err != nil || file == nil {
				t.Fatalf("peer could not trim the old tail: %v", err)
			}
			file.Close()
			release()
			want := int64(6) + secondSize.Size()
			if space, err := a.recorder.cleanStorage(ctx, 0); err != nil || space.Used != want {
				t.Errorf("recount after peer trimmed and released: %d, want %d, err %v", space.Used, want, err)
			}
			return
		}
		// Allow this writer to complete the buffered batch. Its first
		// piece remains on disk from the failed transaction.
		// Other activity frees enough disk for it to finish the batch.
		free.Add(2 << 20)
		if shutdown {
			errFirst = first.saveOfflineProgressUntil(ctx, owner, current, &first.rec, first.prog, time.Now().Add(dvrDatabaseWait))
		} else {
			errFirst = first.saveOfflineProgress(ctx, owner, current, &first.rec, first.prog)
		}
		want := append(append([]byte("first|"), bytes.Repeat([]byte("A"), firstParts[0])...), bytes.Repeat([]byte("B"), firstParts[1])...)
		got, readErr := os.ReadFile(first.rec.Path + dvrPartialSuffix)
		saved, sqlErr := b.recorder.store.RecordingForJob(ctx, first.job.ID)
		if errFirst != nil || readErr != nil || sqlErr != nil || !bytes.Equal(got, want) || saved.SizeBytes != int64(len(want)) {
			t.Fatalf("recovered partial: file %d, want %d, checkpoint %d, errors %v, %v, %v",
				len(got), len(want), saved.SizeBytes, errFirst, readErr, sqlErr)
		}
		return
	}
	select {
	case errSecond = <-secondDone:
		unblock()
	case <-time.After(250 * time.Millisecond):
		unblock()
		errSecond = <-secondDone
	}
	if err := <-firstDone; err != nil {
		t.Errorf("first node could not flush its reserved bytes: %v", err)
	}
	if folder {
		totals, err := b.recorder.store.Totals(ctx, 0)
		if err != nil || !errors.Is(errSecond, errDVRFolderFull) || totals.Bytes != 6<<20+12 {
			t.Fatalf("two nodes spent one folder cap: total %d, second error %v, query error %v", totals.Bytes, errSecond, err)
		}
		return
	}
	if !errors.Is(errSecond, syscall.ENOSPC) || free.Load() < dvrDiskFloor {
		t.Fatalf("two nodes spent one volume reserve: second error %v, remaining above floor %d", errSecond, free.Load()-dvrDiskFloor)
	}
}

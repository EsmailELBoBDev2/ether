package livetv

import (
	"errors"
	"path/filepath"
	"syscall"
	"testing"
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
					release(0)
				}
				t.Fatalf("another flush spent the same space: %v", err)
			}
			// The first write used only four bytes. Releasing its
			// reservation makes the remaining six available.
			free -= 4
			finish(4)
			release, err := s.recorder.reserveDVRAppend(b, 6, true)
			if err != nil {
				t.Fatalf("the next flush could not use the remaining space: %v", err)
			}
			release(0)
		})
	}
}

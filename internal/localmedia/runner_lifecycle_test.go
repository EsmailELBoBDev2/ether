package localmedia

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/store"
)

func TestRunnerKickAfterClose(t *testing.T) {
	svc, err := New(store.OpenTest(t), Options{})
	if err != nil {
		t.Fatal(err)
	}
	runner := NewRunner(svc, RunnerOptions{})
	runner.Close()
	runner.Kick("1")
	runner.KickScan("1")
	runner.KickDir("1", "movies")
	runner.Close() // Drain any work a regression allowed through.

	runner.mu.Lock()
	defer runner.mu.Unlock()
	if len(runner.roots) != 0 {
		t.Fatal("a kick registered a root after Close")
	}
}

func TestRunnerCloseDrainsQueuedKickWithoutStart(t *testing.T) {
	ctx, stop := context.WithTimeout(t.Context(), 10*time.Second)
	defer stop()
	svc, err := New(store.OpenTest(t), Options{})
	if err != nil {
		t.Fatal(err)
	}
	root, err := svc.CreateRoot(ctx, 7, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	finished := make(chan struct{})
	runner := NewRunner(svc, RunnerOptions{
		OnScanFinished: func(context.Context, Root) { close(finished) },
	})
	t.Cleanup(runner.Close)
	closed := make(chan struct{})
	func() {
		// Hold the lifecycle lock until Close has canceled the base
		// context so the accepted scan cannot start ahead of shutdown.
		life := runner.lifecycle(root.ID)
		life.mu.Lock()
		defer life.mu.Unlock()
		runner.KickScan(strconv.FormatInt(root.ID, 10))
		go func() {
			runner.Close()
			close(closed)
		}()
		select {
		case <-runner.baseCtx.Done():
		case <-ctx.Done():
			t.Fatal("Close did not cancel the base context")
		}
	}()

	select {
	case <-closed:
	case <-ctx.Done():
		t.Fatal("Close did not drain the queued scan")
	}
	select {
	case <-finished:
	default:
		t.Fatal("Close returned before the queued scan finished")
	}
}

func TestRunnerCloseCancelsKickAfterStart(t *testing.T) {
	ctx, stop := context.WithTimeout(t.Context(), 10*time.Second)
	defer stop()
	svc, err := New(store.OpenTest(t), Options{})
	if err != nil {
		t.Fatal(err)
	}

	entered := make(chan struct{})
	scanErr := make(chan error, 1)
	runner := NewRunner(svc, RunnerOptions{
		BeginIdentify: func(scanCtx context.Context) context.Context {
			close(entered)
			select {
			case <-scanCtx.Done():
				scanErr <- scanCtx.Err()
			case <-ctx.Done():
				scanErr <- ctx.Err()
			}
			return scanCtx
		},
	})
	t.Cleanup(runner.Close)
	if err := runner.Start(ctx); err != nil {
		t.Fatal(err)
	}
	// Start with no roots so the only scan comes from the kick.
	root, err := svc.CreateRoot(ctx, 7, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	runner.KickScan(strconv.FormatInt(root.ID, 10))
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal("kicked scan did not reach identification")
	}
	runner.Close()

	select {
	case err := <-scanErr:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("scan context error = %v, want context.Canceled", err)
		}
	default:
		t.Fatal("Close returned before the kicked scan left identification")
	}
}

// On a folder that the host shares into this system a file can arrive without
// an event. One check an hour finds it. A folder with events of its own is not
// checked, and neither is one that was scanned within the hour.
func TestRunnerChecksHostSharedFoldersHourly(t *testing.T) {
	for _, tc := range []struct {
		name   string
		shared bool
		after  time.Duration
		found  bool
	}{
		{"shared, an hour later", true, time.Hour + time.Minute, true},
		{"shared, within the hour", true, 50 * time.Minute, false},
		{"local, an hour later", false, time.Hour + time.Minute, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, stop := context.WithTimeout(t.Context(), 30*time.Second)
			defer stop()
			db := store.OpenTest(t)
			svc, err := New(db, Options{})
			if err != nil {
				t.Fatal(err)
			}
			dir := t.TempDir()
			root, err := svc.CreateRoot(ctx, 7, dir)
			if err != nil {
				t.Fatal(err)
			}
			scans := make(chan struct{}, 8)
			var later atomic.Int64
			runner := NewRunner(svc, RunnerOptions{
				PollInterval: 24 * time.Hour, SettleAge: time.Nanosecond,
				Clock:          func() time.Time { return time.Now().Add(time.Duration(later.Load())) },
				OnScanFinished: func(context.Context, Root) { scans <- struct{}{} },
			})
			runner.hostShared = func(string) (bool, error) { return tc.shared, nil }
			t.Cleanup(runner.Close)
			if err := runner.Start(ctx); err != nil {
				t.Fatal(err)
			}
			select {
			case <-scans:
			case <-ctx.Done():
				t.Fatal("the first scan did not finish")
			}
			// The folder stays watched, but nothing reports a change any more.
			id, life := strconv.FormatInt(root.ID, 10), runner.lifecycle(root.ID)
			life.mu.Lock()
			if life.observer == nil || !life.observer.Status(id).Watching {
				t.Fatal("the folder is not watched")
			}
			life.observer.Close()
			life.mu.Unlock()
			if err := os.WriteFile(filepath.Join(dir, "Film (2026).mkv"), make([]byte, 1<<20), 0o644); err != nil {
				t.Fatal(err)
			}
			later.Store(int64(tc.after))
			runner.pollOnceAll(ctx)
			var files int
			if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM local_files`).Scan(&files); err != nil {
				t.Fatal(err)
			}
			if found := files == 1; found != tc.found {
				t.Errorf("found the new file: %v, want %v", found, tc.found)
			}
		})
	}
}

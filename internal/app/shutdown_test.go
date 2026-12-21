package app

import (
	"errors"
	"io"
	"log/slog"
	"net/http"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/perfharness"
	"github.com/braedonsaunders/ether/internal/service"
	"github.com/braedonsaunders/ether/internal/startup"
	"github.com/braedonsaunders/ether/internal/store"
)

func TestShutdownWatchdogTermination(t *testing.T) {
	for _, tc := range []struct {
		name       string
		restart    bool
		supervised bool
		stepStuck  bool
		execErr    error
		wantExec   bool
		wantCode   int
	}{
		{name: "console restart", restart: true, wantExec: true},
		{name: "console restart failed", restart: true, wantExec: true, execErr: errors.New("exec failed"), wantCode: service.ExitCodeRestart},
		{name: "SCM restart", restart: true, supervised: true, wantCode: service.ExitCodeRestart},
		{name: "plain stop"},
		{name: "cleanup step stuck during a backup", stepStuck: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls []string
			var codes []int
			var backupDone chan struct{}
			if tc.stepStuck {
				backupDone = make(chan struct{})
				defer close(backupDone)
			}
			s := &shutdownProgress{
				log:              slog.New(slog.NewTextHandler(io.Discard, nil)),
				tracker:          startup.NewTracker("test", time.Now),
				startBackupDrain: func() <-chan struct{} { return backupDone },
				restarting:       func() bool { return tc.restart },
				terminate: func(restart bool) {
					terminateShutdown(restart, tc.supervised, func() error {
						calls = append(calls, "restart")
						return tc.execErr
					}, func() bool { return false }, func(code int) {
						calls = append(calls, "exit")
						codes = append(codes, code)
					})
				},
			}
			s.mu.Lock()
			s.beginLocked()
			var step *shutdownStep
			if tc.stepStuck {
				step = &shutdownStep{name: "blocked cleanup"}
				s.steps = append(s.steps, step)
			} else {
				s.deadline.Stop()
			}
			s.mu.Unlock()
			s.expire(step)

			wantCalls := []string{"exit"}
			if tc.wantExec {
				wantCalls = []string{"restart", "exit"}
			}
			if !reflect.DeepEqual(calls, wantCalls) || !reflect.DeepEqual(codes, []int{tc.wantCode}) {
				t.Fatalf("termination calls = %v and exit codes = %v, want %v and [%d]", calls, codes, wantCalls, tc.wantCode)
			}
		})
	}
}

func TestShutdownDrainsWatchWritesWhileUpgradeIsPending(t *testing.T) {
	ctx := t.Context()
	seedDir, dir := t.TempDir(), t.TempDir()
	opts := serverStoreOptions(false)
	opts.DataDir, opts.Logger = seedDir, quietLog()
	old := store.WithMigrationCeiling(ctx, map[string]int{"availability_console_reads": 0, "availability_title_checks_retired": 0})
	db, _, err := store.OpenWith(old, opts)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.ExecContext(ctx, `INSERT INTO auth_users(username,title,is_owner,active,origin,created_at,updated_at)
		VALUES('fixture-owner','Fixture Owner',1,1,'local',1,1)`); err != nil {
		t.Fatal(err)
	}
	viewers, err := perfharness.MintCredentials(ctx, db, 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.CheckpointFull(ctx, db); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if err := moveFile(filepath.Join(seedDir, "ether.db"), filepath.Join(dir, "ether.db")); err != nil {
		t.Fatal(err)
	}
	configurePerfScale(t, dir, true, nil)
	withoutInternet(t)

	synctest.Test(t, func(t *testing.T) {
		hold := holdFirstIndexBuild(t)
		s := startIdleServer(t, dir, viewers[0])
		stopped := make(chan error, 1)
		go func() {
			err := <-s.done
			s.a.Close()
			s.front.close()
			stopped <- err
		}()
		var stoppedOK bool
		defer func() {
			close(hold.release)
			s.cancel()
			if !stoppedOK {
				<-stopped
			}
		}()
		select {
		case index := <-hold.held:
			if index != "availability_releases_state" || !store.OnlineUpgrade(ctx, s.a.db).Pending() {
				t.Fatalf("expected the deferred availability index, got %s", index)
			}
		case <-time.After(time.Minute):
			t.Fatalf("no upgrade writer reached its turn: %s", s.log.String())
		}
		_, finishCleanup, ok := s.a.workers.Enter(s.ctx)
		if !ok {
			t.Fatal("could not hold the app worker join")
		}
		releaseCleanup := sync.OnceFunc(finishCleanup)
		defer releaseCleanup()

		uid := viewers[0].ID
		mark, resume, late := core.MovieKey(1), core.MovieKey(2), core.EpisodeKey(1, 1, 1)
		if err := s.a.state.Scrobble(ctx, uid, mark); err != nil {
			t.Fatal(err)
		}
		if err := s.a.state.Progress(ctx, uid, resume, 10*time.Minute, time.Hour, "paused"); err != nil {
			t.Fatal(err)
		}
		if pending := s.a.state.PendingWatchWrites(); pending != 2 {
			t.Fatalf("upgrade writer did not hold both writes: %d pending", pending)
		}
		drained := s.a.state.WatchWritesIdle()

		started := time.Now()
		// This stop does not cancel Run's parent context. Shutdown itself must
		// cancel the upgrade writer before joining any other components.
		s.front.errc <- http.ErrServerClosed
		select {
		case <-drained:
		case <-time.After(2 * time.Second):
			t.Fatalf("early watch drain still has %d writes while the app worker join is held", s.a.state.PendingWatchWrites())
		}

		// Stage a late report during shutdown and hold it until final cleanup
		// has started. It still has only the original shutdown window.
		writer, err := s.a.db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer writer.Rollback()
		if err := s.a.state.Scrobble(ctx, uid, late); err != nil {
			t.Fatal(err)
		}
		if pending := s.a.state.PendingWatchWrites(); pending != 1 {
			t.Fatalf("late report should be queued behind the writer: got %d", pending)
		}
		releaseCleanup()
		time.Sleep(time.Second)
		if err := writer.Rollback(); err != nil {
			t.Fatal(err)
		}

		const totalStopBudget = 10 * time.Second
		select {
		case err := <-stopped:
			stoppedOK = true
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(totalStopBudget - time.Since(started)):
			t.Fatalf("stop exceeded %s: %s", totalStopBudget, s.log.String())
		}
		t.Logf("total stop with queued watch writes: %s", time.Since(started))

		opts := serverStoreOptions(true)
		opts.DataDir, opts.Logger = dir, quietLog()
		reopened, _, err := store.OpenWith(ctx, opts)
		if err != nil {
			t.Fatal(err)
		}
		defer reopened.Close()
		if !store.OnlineUpgrade(ctx, reopened).Pending() {
			t.Fatal("upgrade no longer pending on restart")
		}
		if err := store.FinishUpgradeSnapshot(ctx, reopened); err != nil {
			t.Fatal(err)
		}
		for _, key := range []core.RatingKey{mark, resume, late} {
			var count, offset, completions int64
			if err := reopened.QueryRowContext(ctx, `SELECT view_count,view_offset_ns FROM state_watch WHERE user_id=? AND rating_key=?`, uid, key).Scan(&count, &offset); err != nil {
				t.Fatalf("read persisted watch state for %s: %v", key, err)
			}
			if err := reopened.QueryRowContext(ctx, `SELECT COUNT(*) FROM state_history WHERE user_id=? AND rating_key=? AND completed=1`, uid, key).Scan(&completions); err != nil {
				t.Fatal(err)
			}
			wantCount, wantOffset := int64(1), int64(0)
			if key == resume {
				wantCount, wantOffset = 0, int64(10*time.Minute)
			}
			if count != wantCount || offset != wantOffset || completions != wantCount {
				t.Errorf("%s persisted count=%d offset=%s completed history=%d; want %d, %s, %d",
					key, count, time.Duration(offset), completions, wantCount, time.Duration(wantOffset), wantCount)
			}
		}
	})
}

func TestShutdownWaitsForRequestedBackup(t *testing.T) {
	backupDone := make(chan struct{})
	tracker := startup.NewTracker("test", time.Now)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	s := &shutdownProgress{
		log:              log,
		tracker:          tracker,
		startBackupDrain: func() <-chan struct{} { return backupDone },
		restarting:       func() bool { return false },
		terminate:        func(bool) { t.Error("watchdog expired during a requested backup") },
	}
	s.mu.Lock()
	s.beginLocked()
	timer := s.deadline
	s.mu.Unlock()
	if timer != nil {
		t.Error("overall deadline armed during a requested backup")
	}
	if work := tracker.Snapshot().StopWork; work == nil || work.Kind != "backup" {
		t.Errorf("shutdown work = %+v, want backup", work)
	}
	s.expire(nil)
	s.mu.Lock()
	expired := s.expired
	s.mu.Unlock()
	if expired {
		t.Fatal("overall deadline expired while the backup was active")
	}

	a := &App{shutdown: s}
	front := newFrontDoor(tracker, log)
	drained := make(chan struct{})
	go func() {
		a.drainHTTP(front, time.Second)
		close(drained)
	}()
	select {
	case <-drained:
		t.Error("HTTP finished draining before the backup")
	default:
	}
	close(backupDone)
	select {
	case <-drained:
		s.finish()
	case <-time.After(5 * time.Second):
		t.Fatal("HTTP did not finish draining after the backup")
	}
}

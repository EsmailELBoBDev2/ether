package localmedia

import (
	"context"
	"errors"
	"strconv"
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
	runner.KickScan("1")
	runner.Close() // Drain any work a regression allowed through.

	runner.mu.Lock()
	defer runner.mu.Unlock()
	if len(runner.roots) != 0 {
		t.Fatal("KickScan registered a root after Close")
	}
}

func TestRunnerCloseCancelsKickWithoutStart(t *testing.T) {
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

package transcode

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/core"
)

// newDeferredManager builds a manager that defers detection on the fake
// runner, as a server does.
func newDeferredManager(t *testing.T, fr *fakeRunner) *Manager {
	t.Helper()
	dir := t.TempDir()
	for _, name := range []string{"ffmpeg", "ffprobe"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	m, err := New(config.Transcode{TempDir: filepath.Join(dir, "tmp")}, testLogger(t),
		WithRunner(fr), withFinder(finder{goos: "darwin", exeDir: dir, isExec: isExecutable}), WithDeferredDetection())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = m.Close() })
	return m
}

func (f *fakeRunner) commands() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.runCalls) + len(f.probeCalls) + len(f.starts)
}

func TestDeferredDetectionRunsNoFFmpegUntilWorkNeedsIt(t *testing.T) {
	fr := newFakeRunner()
	m := newDeferredManager(t, fr)
	if n := fr.commands(); n != 0 {
		t.Fatalf("New ran %d FFmpeg commands; a deferred manager runs none", n)
	}
	if m.FFmpegPath() == "" || m.FFprobePath() == "" {
		t.Fatal("the executables are known before detection")
	}
	if !m.Capability().Testing {
		t.Fatal("the capability card shows the check in progress before detection")
	}

	// Direct Play needs nothing the probe finds: it neither waits nor starts it.
	mp4 := mustParse(t, "mp4_h264_aac.json")
	if d := m.Decide(mp4, plexWeb, allow()); d.Kind != core.DecisionDirectPlay {
		t.Fatalf("decision = %s, want direct play", d.Kind)
	}
	if m.HardwareDetected() || fr.commands() != 0 {
		t.Fatalf("a Direct Play decision started detection (%d commands)", fr.commands())
	}

	// A decision that encodes waits for the detection it starts, and
	// plans with what it found.
	hdr := mustParse(t, "mkv_hevc_hdr10.json")
	d := m.Decide(hdr, plexWeb, allow())
	if d.Kind == core.DecisionDirectPlay {
		t.Fatalf("decision = %s, want an encode", d.Kind)
	}
	if !m.HardwareDetected() || fr.commands() == 0 {
		t.Fatal("an encoding decision did not wait for detection")
	}
	if got := m.HWAccel().Name; got != AccelVideoToolbox {
		t.Fatalf("hardware = %q after detection, want %q", got, AccelVideoToolbox)
	}
	if m.Capability().Testing {
		t.Fatal("the capability card still shows the check after it finished")
	}
}

func TestDeferredDetectionStartsOnRequest(t *testing.T) {
	fr := newFakeRunner()
	m := newDeferredManager(t, fr)
	m.StartHardwareDetection()
	m.StartHardwareDetection()
	if got := m.HWAccel().Name; got != AccelVideoToolbox {
		t.Fatalf("hardware = %q, want %q", got, AccelVideoToolbox)
	}
	if m.currentHardware().pending {
		t.Fatal("the detected state is still marked pending")
	}
}

func TestDeferredDetectionWaitEndsWhenClosed(t *testing.T) {
	fr := newFakeRunner()
	m := newDeferredManager(t, fr)
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	// Work asked of a closed manager gets the CPU state instead of waiting
	// for a detection that can no longer run.
	if got := m.HWAccel().Name; got != AccelNone {
		t.Fatalf("hardware = %q on a closed manager, want %q", got, AccelNone)
	}
}

func TestDeferredDetectionFailureKeepsExecutables(t *testing.T) {
	fr := newFakeRunner()
	fr.encoders = "" // -encoders fails to list anything usable
	m := newDeferredManager(t, fr)
	path := m.FFmpegPath()
	m.StartHardwareDetection()
	_ = m.HWAccel()
	if !m.HardwareDetected() {
		t.Fatal("detection did not finish")
	}
	if m.FFmpegPath() != path {
		t.Fatalf("FFmpeg path = %q after detection, want %q", m.FFmpegPath(), path)
	}
}

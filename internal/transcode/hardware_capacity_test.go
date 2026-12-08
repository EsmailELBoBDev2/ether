package transcode

import (
	"errors"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
)

func TestHardwareCapacityHoldsUntilProcessExit(t *testing.T) {
	fake := newFakeRunner()
	waiting := make(chan struct{})
	log := slog.New(slog.NewTextHandler(&hardwareQueueLog{waiting: waiting}, nil))
	runner := hardwareRunner{Runner: fake, gate: &hardwareCapacity{}, log: log}
	other := hardwareRunner{Runner: fake, gate: runner.gate, log: log}
	heavy := Command{Args: []string{"-c:v", "hevc_vaapi", "-vaapi_device", "/dev/dri/renderD128"},
		hardwareLoad: hardwareLoad{width: 3840, height: 2160, tenBit: true}}
	light := Command{Args: []string{"-c:v", "h264_qsv", "-qsv_device", "/dev/dri/renderD128"},
		hardwareLoad: hardwareLoad{width: 1920, height: 1080}}
	// Use a controllable FFmpeg stand-in so the encoder stays charged even
	// after cancellation has been signaled but before process exit.
	child := &fakeProc{done: make(chan struct{}), kill: make(chan struct{})}
	start := func(Command) (Process, error) { return child, nil }
	active, err := runner.startUsing(t.Context(), heavy, start)
	if err != nil {
		t.Fatal(err)
	}
	go active.Stop()
	<-child.kill

	result := make(chan *hardwareReservation, 1)
	go func() {
		res, _ := other.gate.acquire(t.Context(), light, log)
		result <- res
	}()
	<-waiting
	select {
	case <-result:
		t.Fatal("replacement admitted before the old encoder exited")
	default:
	}
	close(child.done)
	<-active.Done()
	if res := <-result; res == nil {
		t.Fatal("replacement was not admitted after process exit")
	} else {
		res.release()
	}

	failed := &fakeProc{done: make(chan struct{}), err: errors.New("driver failed")}
	p, err := runner.startUsing(t.Context(), heavy, func(Command) (Process, error) { return failed, nil })
	if err != nil {
		t.Fatal(err)
	}
	close(failed.done)
	<-p.Done()
	if _, err := other.gate.acquire(t.Context(), light, log); !errors.Is(err, ErrTooManyTranscodes) {
		t.Fatalf("same-device retry after failure: %v", err)
	}
	different := heavy
	different.Args = []string{"-c:v", "hevc_vaapi", "-vaapi_device", "/dev/dri/renderD199"}
	res, err := other.gate.acquire(t.Context(), different, log)
	if err != nil {
		t.Fatalf("different device blocked: %v", err)
	}
	res.release()
}

type hardwareQueueLog struct {
	waiting chan struct{}
	once    sync.Once
}

func (w *hardwareQueueLog) Write(p []byte) (int, error) {
	if strings.Contains(string(p), "Waiting for the graphics processor") {
		w.once.Do(func() { close(w.waiting) })
	}
	return io.Discard.Write(p)
}

func TestHardwareEncodeWeight(t *testing.T) {
	hd := hardwareLoad{width: 1920, height: 1080}
	uhd := hardwareLoad{width: 3840, height: 2160, tenBit: true}
	if got := hd.weight(integratedEncodeBudget); got != 2 {
		t.Errorf("1080p 8-bit costs %d units, want 2", got)
	}
	if got := uhd.weight(integratedEncodeBudget); got != integratedEncodeBudget {
		t.Errorf("4K Main10 costs %d units, want all %d", got, integratedEncodeBudget)
	}
	hd.speed = 1.8
	if got := hd.weight(integratedEncodeBudget); got != integratedEncodeBudget {
		t.Errorf("measured 1.8x real-time route costs %d units, want all %d", got, integratedEncodeBudget)
	}
	_, _, weight := hardwareCommand(Command{Args: []string{"-hwaccel", "vaapi", "-c:v", "copy"}})
	if weight != 0 {
		t.Errorf("copy with hardware decode charged %d units", weight)
	}
}

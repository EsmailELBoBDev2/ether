package livetv

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

type recordingSampleCounter struct {
	io.ReaderAt
	reads int
	bytes int64
}

func (r *recordingSampleCounter) ReadAt(p []byte, off int64) (int, error) {
	n, err := r.ReaderAt.ReadAt(p, off)
	r.reads++
	r.bytes += int64(n)
	return n, err
}

func TestDVRLegacyRecordingClockSamplesSparseFile(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip(err)
	}
	dir := t.TempDir()
	piecePath := filepath.Join(dir, "piece.ts")
	runDVRClockTool(t, ffmpeg, "-f", "lavfi", "-i", "color=size=64x64:rate=12", "-t", "2",
		"-c:v", "libx264", "-threads", "1", "-preset", "ultrafast", "-f", "mpegts", piecePath)
	piece, err := os.ReadFile(piecePath)
	if err != nil {
		t.Fatal(err)
	}
	padded := make([]byte, dvrClockProbeSize)
	copy(padded, piece)
	for at := len(piece); at < len(padded); at += tsPacket {
		copy(padded[at:], []byte{0x47, 0x1f, 0xff, 0x10})
	}
	file, err := os.Create(filepath.Join(dir, "sparse.ts"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	const size = int64(10<<30) / tsPacket * tsPacket
	const pictures = 1000 * time.Second
	if err := file.Truncate(size); err != nil {
		t.Fatal(err)
	}
	for i := range dvrClockProbes {
		off := (size - dvrClockProbeSize) * int64(i) / int64(dvrClockProbes-1)
		off -= off % tsPacket
		b := shiftTS(padded, off*90000*int64(pictures/time.Second)/size, nil)
		if _, err := file.WriteAt(b, off); err != nil {
			t.Fatal(err)
		}
	}
	counter := &recordingSampleCounter{ReaderAt: file}
	spans, err := FindDVRClockSpans(counter, size, pictures)
	if err != nil || len(spans) != 0 || counter.reads != dvrClockProbes || counter.bytes != dvrClockProbes*dvrClockProbeSize {
		t.Fatalf("%d reads, %d bytes for a 10 GiB file, spans %v, error %v", counter.reads, counter.bytes, spans, err)
	}
}

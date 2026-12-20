package catalog

import (
	"testing"
	"time"
)

// A pacer sizes background chunks from the holds it has measured: a slow
// database gets small chunks, a fast one gets the full limit, and a chunk
// is never empty.
func TestChunkPacerSizesChunksToTheHoldTarget(t *testing.T) {
	var p chunkPacer
	if got := p.rows(64); got != chunkPacerStartRows {
		t.Fatalf("first chunk = %d rows, want %d", got, chunkPacerStartRows)
	}
	if got := p.rows(3); got != 3 {
		t.Fatalf("first chunk under a limit of 3 = %d rows", got)
	}
	// 65 ms a row, as on #1730's server: one row at a time.
	for range chunkPacerWindow {
		p.observe(8, 8*65*time.Millisecond)
	}
	if got := p.rows(64); got != 1 {
		t.Fatalf("at 65 ms a row the chunk is %d rows, want 1", got)
	}
	// A fast database converges on the target.
	for range chunkPacerWindow {
		p.observe(10, 10*time.Millisecond)
	}
	if got := p.rows(64); got != int(chunkHoldTarget/time.Millisecond) {
		t.Fatalf("at 1 ms a row the chunk is %d rows, want about %d", got, int(chunkHoldTarget/time.Millisecond))
	}
	if got := p.rows(16); got != 16 {
		t.Fatalf("the limit caps the chunk: got %d", got)
	}
	// One chunk that met a disk stall does not shrink the next.
	p.observe(10, 10*time.Second)
	if got := p.rows(64); got != int(chunkHoldTarget/time.Millisecond) {
		t.Fatalf("after one stalled chunk the chunk is %d rows", got)
	}
	// Nothing measured leaves the estimate alone.
	before := p.rows(64)
	p.observe(0, time.Second)
	p.observe(5, 0)
	if got := p.rows(64); got != before {
		t.Fatalf("an empty observation moved the chunk from %d to %d rows", before, got)
	}
}

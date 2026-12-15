package stream

import (
	"fmt"
	"testing"

	"github.com/braedonsaunders/ether/internal/nzb"
)

func makeStagedTestFile(index int, name string, slots int) *postedFile {
	f := &nzb.File{Name: name, ExpectedSegments: slots}
	f.Segments = make([]nzb.Segment, slots)
	for i := range slots {
		f.Segments[i] = nzb.Segment{
			Number:    i + 1,
			Bytes:     750 * 1024,
			MessageID: fmt.Sprintf("%s-%d", name, i+1),
		}
	}
	return newPostedFile(index, f, 0, nil)
}

// assertProbePartition verifies that first and rest form an exact,
// order-preserving, disjoint partition of plan.
func assertProbePartition(t *testing.T, plan, first, rest []healthProbe) {
	t.Helper()
	if len(first)+len(rest) != len(plan) {
		t.Fatalf("len(first)=%d + len(rest)=%d != len(plan)=%d", len(first), len(rest), len(plan))
	}
	pos := make(map[slotRef]int, len(plan))
	for i, p := range plan {
		if _, dup := pos[p.ref]; dup {
			t.Fatalf("plan contains duplicate probe ref %+v", p.ref)
		}
		pos[p.ref] = i
	}
	seen := make([]bool, len(plan))
	checkOrder := func(name string, sub []healthProbe) {
		prev := -1
		for _, p := range sub {
			idx, ok := pos[p.ref]
			if !ok {
				t.Fatalf("%s contains probe %+v not in plan", name, p.ref)
			}
			if plan[idx] != p {
				t.Fatalf("%s probe %+v differs from plan[%d]=%+v", name, p, idx, plan[idx])
			}
			if idx <= prev {
				t.Fatalf("%s broke plan order: idx %d after %d", name, idx, prev)
			}
			if seen[idx] {
				t.Fatalf("plan[%d] (%+v) appeared in both stages or twice", idx, p.ref)
			}
			seen[idx] = true
			prev = idx
		}
	}
	checkOrder("first", first)
	checkOrder("rest", rest)
	for i, ok := range seen {
		if !ok {
			t.Fatalf("plan[%d] (%+v) omitted from both stages", i, plan[i].ref)
		}
	}
}

func TestSplitHealthProbesLargeReleaseStage1BudgetAndInvariants(t *testing.T) {
	e := newTestEngine(t, newFakeFetcher(), nil, Options{})
	const totalSlots = 67_000 // ~49 GB 4K remux at ~750 KiB/article
	pf := makeStagedTestFile(0, "remux.mkv", totalSlots)
	files := []*postedFile{pf}

	plan, spreadLen, statUntrusted := e.healthProbes(files, 0)
	if statUntrusted {
		t.Fatal("expected STAT-trusted mode")
	}

	for _, quick := range []bool{false, true} {
		mode := "normal"
		wantStride := stagedSpreadStride
		if quick {
			mode = "quick"
			wantStride = quickSpreadStride
		}
		t.Run(mode, func(t *testing.T) {
			first, rest := splitHealthProbes(plan, files, spreadLen, quick)
			assertProbePartition(t, plan, first, rest)

			firstSlots := make(map[int]healthProbe, len(first))
			for _, p := range first {
				firstSlots[p.ref.slot] = p
			}
			restSlots := make(map[int]healthProbe, len(rest))
			for _, p := range rest {
				restSlots[p.ref.slot] = p
			}

			// Baseline opening head (0..11) must be in Stage 1.
			for slot := range healthHeadMinSlots {
				if _, ok := firstSlots[slot]; !ok {
					t.Fatalf("Stage 1 missed baseline head slot %d", slot)
				}
			}

			// Scaled head slots beyond healthHeadMinSlots (12..127) must defer to Stage 2
			// (on a 67k-slot file with 256 spread samples, the first non-zero spread slot
			// is ~262, so slots 12..127 are purely from scaledHeadSlots).
			for slot := healthHeadMinSlots; slot < healthHeadMaxSlots; slot++ {
				if _, ok := restSlots[slot]; !ok {
					t.Fatalf("expected scaled head slot %d in Stage 2, not Stage 1", slot)
				}
			}

			// Last article must be in Stage 1.
			if _, ok := firstSlots[totalSlots-1]; !ok {
				t.Fatalf("Stage 1 missed last slot %d", totalSlots-1)
			}

			// BODY probes: all in Stage 1 for normal, exactly 1 for quick.
			firstBodies, restBodies := 0, 0
			for _, p := range first {
				if p.body {
					firstBodies++
				}
			}
			for _, p := range rest {
				if p.body {
					restBodies++
				}
			}
			if !quick {
				if firstBodies != 2 || restBodies != 0 {
					t.Fatalf("normal BODY split = (%d first, %d rest), want (2, 0)", firstBodies, restBodies)
				}
			} else {
				if firstBodies != 1 || restBodies != 1 {
					t.Fatalf("quick BODY split = (%d first, %d rest), want (1, 1)", firstBodies, restBodies)
				}
			}

			// Strided spread samples must land in Stage 1.
			for i := 0; i < spreadLen; i += wantStride {
				if _, ok := firstSlots[plan[i].ref.slot]; !ok {
					t.Fatalf("Stage 1 missed strided spread index %d (slot %d)", i, plan[i].ref.slot)
				}
			}

			// Stage 1 should stay compact (~57 normal, ~35 quick) vs full plan (~371).
			maxStage1 := 70
			if quick {
				maxStage1 = 45
			}
			if len(first) > maxStage1 {
				t.Fatalf("Stage 1 too large: %d probes (want <= %d; full plan = %d)", len(first), maxStage1, len(plan))
			}
			if len(rest) == 0 {
				t.Fatal("expected non-empty Stage 2 for large release")
			}
		})
	}
}

func TestSplitHealthProbesMultiVolumeArchive(t *testing.T) {
	e := newTestEngine(t, newFakeFetcher(), nil, Options{})
	const volumeCount, slotsPerVol = 60, 700
	files := make([]*postedFile, volumeCount)
	for i := range volumeCount {
		files[i] = makeStagedTestFile(i, fmt.Sprintf("movie.part%03d.rar", i+1), slotsPerVol)
	}

	plan, spreadLen, _ := e.healthProbes(files, 0)
	first, rest := splitHealthProbes(plan, files, spreadLen, false)
	assertProbePartition(t, plan, first, rest)

	firstSet := make(map[slotRef]bool, len(first))
	for _, p := range first {
		firstSet[p.ref] = true
	}
	restSet := make(map[slotRef]bool, len(rest))
	for _, p := range rest {
		restSet[p.ref] = true
	}

	// Baseline head of volume 0 and last slot of final volume are in Stage 1.
	for slot := range healthHeadMinSlots {
		if !firstSet[slotRef{files[0], slot}] {
			t.Fatalf("Stage 1 missed volume 0 head slot %d", slot)
		}
	}
	if !firstSet[slotRef{files[volumeCount-1], slotsPerVol - 1}] {
		t.Fatal("Stage 1 missed final volume last slot")
	}

	// Scaled head slots (12..127) and intermediate volume endpoints not hit by
	// strided spread must defer to Stage 2.
	for slot := healthHeadMinSlots; slot < healthHeadMaxSlots; slot++ {
		if !restSet[slotRef{files[0], slot}] {
			t.Fatalf("expected volume 0 scaled head slot %d in Stage 2", slot)
		}
	}
	volEndpointsInRest := 0
	for i := 1; i < volumeCount-1; i++ {
		if restSet[slotRef{files[i], 0}] {
			volEndpointsInRest++
		}
		if restSet[slotRef{files[i], slotsPerVol - 1}] {
			volEndpointsInRest++
		}
	}
	if volEndpointsInRest == 0 {
		t.Fatal("expected intermediate volume endpoints to defer to Stage 2")
	}
}

func TestSplitHealthProbesSmallRelease(t *testing.T) {
	e := newTestEngine(t, newFakeFetcher(), nil, Options{})
	pf := makeStagedTestFile(0, "short.mkv", 8)
	files := []*postedFile{pf}

	plan, spreadLen, _ := e.healthProbes(files, 0)
	first, rest := splitHealthProbes(plan, files, spreadLen, false)
	assertProbePartition(t, plan, first, rest)

	if len(first) != 8 || len(rest) != 0 {
		t.Fatalf("small release split = (%d first, %d rest), want (8, 0)", len(first), len(rest))
	}
}

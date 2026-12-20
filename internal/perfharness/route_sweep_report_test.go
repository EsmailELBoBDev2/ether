package perfharness

import (
	"fmt"
	"io"
	"strings"
	"testing"
)

func TestRouteSweepFingerprintEvidence(t *testing.T) {
	small := SweepSample{Work: SweepWork{Statements: map[string]SweepStatementWork{
		"select bounded": {Count: 1},
		"select grew":    {Count: 1, ScanRows: 100, SortRows: 100},
		"select removed": {Count: 1},
	}}}
	large := SweepSample{Work: SweepWork{Statements: map[string]SweepStatementWork{
		"select bounded":             {Count: 1},
		"select grew":                {Count: 1, ScanRows: 1000, SortRows: 1000},
		"update items set title = ?": {Count: 1, Write: true},
	}}}
	large.Trace.WriteTransactions = 1
	for i := range 30 {
		large.Work.Statements[fmt.Sprintf("select item_%02d", i)] = SweepStatementWork{Count: 2}
	}
	issues := []string{sweepCountVerdict, sweepScanVerdict, sweepSortVerdict, sweepWriteVerdict}
	failure := newSweepFailure(SweepKey{}, "sample", issues, small, large)
	if len(failure.FingerprintDiffs) != 25 || failure.Omitted != 8 {
		t.Fatalf("got %d displayed and %d omitted fingerprints", len(failure.FingerprintDiffs), failure.Omitted)
	}
	var report strings.Builder
	failure.writeStatements(&report)
	for _, want := range []string{
		"calls 0/1 | write calls 0/1 | update items set title = ?",
		"est. scan rows 100/1000 | est. sort rows 100/1000 | select grew",
		"+8 more fingerprints",
		"Write transactions 0/1",
	} {
		if !strings.Contains(report.String(), want) {
			t.Errorf("report did not contain %q:\n%s", want, report.String())
		}
	}
	if strings.Contains(report.String(), "select bounded") {
		t.Error("report included unchanged bounded SQL")
	}

	// An absent fingerprint is reported with zero calls at that scale.
	delete(large.Work.Statements, "update items set title = ?")
	for i := range 30 {
		delete(large.Work.Statements, fmt.Sprintf("select item_%02d", i))
	}
	failure = newSweepFailure(SweepKey{}, "sample", []string{sweepCountVerdict}, small, large)
	if len(failure.FingerprintDiffs) != 1 {
		t.Fatalf("got %d count differences, want 1", len(failure.FingerprintDiffs))
	}
	if diff := failure.FingerprintDiffs[0]; diff.SQL != "select removed" || diff.Count == nil || *diff.Count != (sweepScalePair{Small: 1}) {
		t.Errorf("wrong count difference: %+v", diff)
	}
}

func TestRouteSweepItemLoops(t *testing.T) {
	key := SweepKey{MatrixRouteKey: MatrixRouteKey{Surface: "plex", Method: "GET", Pattern: "/hubs"}, Phase: "warm"}
	sample := func(arguments int) SweepResults {
		return SweepResults{key: {Status: 200, Work: SweepWork{Statements: map[string]SweepStatementWork{
			"select * from releases where title = ?": {Count: int64(arguments), Arguments: arguments, Site: "internal/a.go:1 < internal/b.go:2"},
		}}}}
	}
	// The same per-item loop at both scales grows nothing; the loop itself fails.
	failures := CompareRouteSweep(io.Discard, sample(SweepLoopLimit+1), sample(SweepLoopLimit+1))
	if len(failures) != 1 || len(failures[0].Verdicts) != 2 || !strings.Contains(failures[0].Verdicts[0], "small: "+sweepLoopVerdict) ||
		!strings.Contains(failures[0].Verdicts[0], "with 9 different arguments at internal/a.go:1 < internal/b.go:2") {
		t.Fatalf("per-item loop was not reported: %+v", failures)
	}
	if failures := CompareRouteSweep(io.Discard, sample(SweepLoopLimit), sample(SweepLoopLimit)); len(failures) != 0 {
		t.Fatalf("a statement within the limit failed: %+v", failures)
	}
}

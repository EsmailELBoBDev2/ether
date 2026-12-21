package app

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/perfharness"
)

func TestComparePerfScalesStatementCeiling(t *testing.T) {
	for _, phase := range []string{"warm", "cold", "first", "cold Home"} {
		t.Run(phase, func(t *testing.T) {
			for _, tc := range []struct {
				name         string
				small, large int64
				fail         bool
			}{
				{"exact ceiling", 100, 170, false},
				{"one over", 100, 171, true},
				{"below fractional ceiling", 11, 36, false},
				{"above fractional ceiling", 11, 37, true},
				{"zero baseline at ceiling", 0, 20, false},
				{"zero baseline over ceiling", 0, 21, true},
				{"improvement", 100, 10, false},
			} {
				t.Run(tc.name, func(t *testing.T) {
					s, l := perfComparisonRow(phase, tc.small), perfComparisonRow(phase, tc.large)
					var report bytes.Buffer
					failures := comparePerfScales(&report, []*perfharness.Row{s}, []*perfharness.Row{l})
					wantCounts := fmt.Sprintf("%d → %d", tc.small, tc.large)
					if tc.fail {
						want := "statements grow with the library (" + wantCounts + ")"
						if len(failures) != 1 || !strings.Contains(failures[0].why, want) || failures[0].strict != (phase == "cold Home") {
							t.Fatalf("want failure %q for %s, got %+v", want, phase, failures)
						}
					} else if len(failures) != 0 {
						t.Fatalf("statement difference should be reported without failing: %+v", failures)
					}
					if !strings.Contains(report.String(), wantCounts) || !strings.Contains(report.String(), "large "+l.StatementSamples[0].Phase+" (sample)") {
						t.Fatalf("original counts or statement diagnostics missing from report:\n%s", &report)
					}
				})
			}
		})
	}
}

func TestComparePerfScalesReportsOriginalExportWork(t *testing.T) {
	s, l := perfComparisonRow("cold", 10), perfComparisonRow("cold", 100)
	s.Bytes, l.Bytes, l.Export = 100, 1000, true
	const sql = "SELECT id FROM titles WHERE id IN (?, ?)"
	for _, row := range []*perfharness.Row{s, l} {
		trace := &row.StatementSamples[0].Trace
		data := fmt.Sprintf(`{"statements":[{"sql":%q,"site":"browse","count":%d}]}`, sql, trace.Queries)
		if err := json.Unmarshal([]byte(data), trace); err != nil {
			t.Fatal(err)
		}
	}
	var report bytes.Buffer
	if failures := comparePerfScales(&report, []*perfharness.Row{s}, []*perfharness.Row{l}); len(failures) != 0 {
		t.Fatalf("export work grew in proportion to response bytes: %+v", failures)
	}
	for _, want := range []string{
		"the owner's cold-pass statements 10 → 100",
		"small cold (sample), 10 counted statements",
		"large cold (sample), 100 counted statements",
		"SELECT id FROM titles WHERE id IN (?...) [browse]",
	} {
		if !strings.Contains(report.String(), want) {
			t.Errorf("report is missing %q:\n%s", want, &report)
		}
	}
}

func TestComparePerfScalesMissingRequiredColdHome(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(s, l *perfharness.Row) ([]*perfharness.Row, []*perfharness.Row)
		want   string
	}{
		{"missing small row", func(s, l *perfharness.Row) ([]*perfharness.Row, []*perfharness.Row) {
			return nil, []*perfharness.Row{l}
		}, "missing small-catalogue Home sample"},
		{"missing large row", func(s, l *perfharness.Row) ([]*perfharness.Row, []*perfharness.Row) {
			return []*perfharness.Row{s}, nil
		}, "missing large-catalogue Home sample"},
		{"no accepted cold sample", func(s, l *perfharness.Row) ([]*perfharness.Row, []*perfharness.Row) {
			l.ColdWork = perfharness.Work{}
			return []*perfharness.Row{s}, []*perfharness.Row{l}
		}, "missing successful cold Home sample"},
		{"no cold trace", func(s, l *perfharness.Row) ([]*perfharness.Row, []*perfharness.Row) {
			s.StatementSamples = nil
			return []*perfharness.Row{s}, []*perfharness.Row{l}
		}, "missing successful cold Home sample"},
		{"rejected HTTP 200", func(s, l *perfharness.Row) ([]*perfharness.Row, []*perfharness.Row) {
			l.Errors = []string{"cold 200 cold Home did not complete"}
			return []*perfharness.Row{s}, []*perfharness.Row{l}
		}, "large cold 200 cold Home did not complete"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, l := tc.change(perfComparisonRow("cold Home", 10), perfComparisonRow("cold Home", 10))
			failures := comparePerfScales(&bytes.Buffer{}, s, l)
			if len(failures) != 1 || !failures[0].strict || !strings.Contains(failures[0].why, tc.want) {
				t.Fatalf("want strict failure %q, got %+v", tc.want, failures)
			}
		})
	}
}

func TestComparePerfScalesKeepsOtherRegressions(t *testing.T) {
	for _, tc := range []struct {
		name, phase string
		change      func(s, l *perfharness.Row)
		want        string
	}{
		{"step rows", "warm", func(_, l *perfharness.Row) {
			l.RowsBound, l.RowsMax = 100, 101
		}, "rows read 101 over the step's bound 100"},
		{"page rows", "warm", func(s, l *perfharness.Row) {
			s.PageCounted, l.PageCounted = true, true
			l.PageRows, l.PageBound, l.PageItems = 101, 100, 1
		}, "rows read 101 over what its 1 titles render (100)"},
		{"cold rows", "cold Home", func(_, l *perfharness.Row) {
			l.ColdWork.Rows = 2001
		}, "cold-pass rows grow with the library (0 → 2001)"},
		{"warm response time", "warm", func(_, l *perfharness.Row) {
			l.WarmP50 = 2*time.Second + time.Nanosecond
		}, "warm p50 2.000000001s over 2s"},
		{"database time", "warm", func(s, l *perfharness.Row) {
			s.DBTime, l.DBTime = 10*time.Millisecond, 150*time.Millisecond+time.Nanosecond
		}, "database time grows with the library"},
		{"cold Home writes", "cold Home", func(_, l *perfharness.Row) {
			l.StatementSamples[0].Trace.Writes = 1
		}, "cold Home wrote 1 statements"},
		{"failed response", "warm", func(_, l *perfharness.Row) {
			l.Status, l.Errors = "ERROR", []string{"warm 503 HTTP 503"}
		}, "large library request failed: warm 503 HTTP 503"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, l := perfComparisonRow(tc.phase, 10), perfComparisonRow(tc.phase, 11)
			tc.change(s, l)
			failures := comparePerfScales(&bytes.Buffer{}, []*perfharness.Row{s}, []*perfharness.Row{l})
			if len(failures) != 1 || !strings.Contains(failures[0].why, tc.want) {
				t.Fatalf("want failure %q, got %+v", tc.want, failures)
			}
		})
	}
}

func perfComparisonRow(phase string, queries int64) *perfharness.Row {
	row := &perfharness.Row{Client: "plex-appletv", Step: "/hubs", Status: "ok"}
	if phase == "cold Home" {
		row.ColdHome, phase = true, "cold"
		row.Step = "/hubs cold Home"
	}
	row.StatementSamples = []perfharness.StatementSample{
		{Phase: phase, Trace: perfharness.TraceRecord{Tag: "sample", Queries: queries}},
	}
	work := perfharness.Work{Queries: queries, Samples: 1}
	switch phase {
	case "warm":
		row.QueriesMin, row.QueriesMax = queries, queries
	case "cold":
		row.ColdWork = work
	case "first":
		row.FirstWork = work
	}
	return row
}

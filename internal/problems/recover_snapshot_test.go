package problems

import (
	"testing"
)

// Start-up recoveries read their kinds' open rows once per process; a row a
// previous run opened, and one this run opens later, still resolve.
func TestStartupRecoveryReadsOpenRowsOnce(t *testing.T) {
	ctx := t.Context()
	first, _ := newTestService(t, Options{})
	first.Report(ctx, Occurrence{Type: TypeOptionalStartup, Subject: Subject{Kind: "integration", ID: "n:a", Name: "A"}})

	svc := New(Options{DB: first.db, Now: first.now})
	svc.Recover(ctx, TypeOptionalStartup, "n:b", "")
	if svc.recoverable == nil || !svc.recoverable[key(TypeOptionalStartup, "n:a")] || len(svc.recoverable) != 1 {
		t.Fatalf("recovery snapshot = %v", svc.recoverable)
	}
	svc.Recover(ctx, TypeOptionalStartup, "n:a", "")
	svc.Report(ctx, Occurrence{Type: TypeOptionalStartup, Subject: Subject{Kind: "integration", ID: "n:c", Name: "C"}})
	svc.Recover(ctx, TypeOptionalStartup, "n:c", "")
	var open int
	if err := svc.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM problems WHERE status=?`, StatusOpen).Scan(&open); err != nil || open != 0 {
		t.Fatalf("open problems = %d, err = %v", open, err)
	}
	if len(svc.recoverable) != 0 {
		t.Fatalf("recovery snapshot after resolving = %v", svc.recoverable)
	}
}

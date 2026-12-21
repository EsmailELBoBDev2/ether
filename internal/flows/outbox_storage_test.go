package flows

import (
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/events"
)

func TestOutboxDrainsPastDeletedFlowInTriggerSnapshot(t *testing.T) {
	ctx := t.Context()
	clk := newFakeClock(time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC))
	st := openTestSQLStore(t, clk)
	eng := NewEngine(EngineOptions{Store: st, Now: clk.Now})
	save := func(name, pattern string) *Flow {
		t.Helper()
		f, err := st.SaveFlow(ctx, Flow{
			Name: name, Enabled: true,
			Graph: Graph{Nodes: []Node{{
				ID: "trigger", Kind: NodeTriggerEvent,
				Config: mustRawJSON(t, EventTriggerConfig{Events: []string{pattern}}),
			}}},
		})
		if err != nil {
			t.Fatal(err)
		}
		return f
	}
	deleted := save("Deleted flow", "fixture.first")
	active := save("Active flow", "fixture.*")
	if err := eng.ReloadFlows(ctx); err != nil {
		t.Fatal(err)
	}
	if err := st.DeleteFlow(ctx, deleted.ID); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"first", "second"} {
		ev := newTestEvent(name, "fixture."+name, events.Correlation{}, nil)
		if inserted, err := eng.outbox.Enqueue(ctx, ev); err != nil || !inserted {
			t.Fatalf("enqueue %s: inserted=%v err=%v", name, inserted, err)
		}
	}
	if !eng.drainOutbox(ctx) {
		t.Fatal("outbox drain failed with a deleted trigger in the snapshot")
	}
	if pending, err := eng.outbox.ListPending(ctx, 10); err != nil || len(pending) != 0 {
		t.Fatalf("pending outbox after drain: %v, %v", pending, err)
	}
	for _, id := range []string{"first", "second"} {
		run, err := st.GetRun(ctx, EventRunID(active.ID, "trigger", id))
		if err != nil || run.EventID != id {
			t.Fatalf("active flow run for %s: %+v, %v", id, run, err)
		}
	}
	if exists, err := st.RunExists(ctx, EventRunID(deleted.ID, "trigger", "first")); err != nil || exists {
		t.Fatalf("deleted flow disposition exists: %v, %v", exists, err)
	}
}

func TestFlowDispositionPrunePreservesReplayWindowAndOutbox(t *testing.T) {
	ctx := t.Context()
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	clk := newFakeClock(now)
	st := openTestSQLStore(t, clk)
	f, err := st.SaveFlow(ctx, Flow{Name: "Retention", Graph: Graph{SchemaVersion: SchemaVersion}})
	if err != nil {
		t.Fatal(err)
	}
	old := now.Add(-defaultOutboxMaxAge - time.Hour)
	outbox := NewOutboxStore(st.db, clk.Now)
	admit := func(eventID string, at time.Time, status RunStatus) {
		t.Helper()
		id := EventRunID(f.ID, "trigger", eventID)
		run := Run{FlowID: f.ID, admission: &eventAdmission{id: id, eventID: eventID}}
		if status != "" {
			run.ID, run.Status, run.StartedAt = id, status, at
		}
		if _, _, err := st.CommitOutboxEvent(ctx, 0, at, []Run{run}, nil); err != nil {
			t.Fatal(err)
		}
	}
	admit("old", old, "")
	admit("pending", old, "")
	admit("active", old, RunPending)
	admit("recent", now.Add(-time.Hour), RunCompleted)
	if _, err := st.db.ExecContext(ctx, `INSERT INTO flows_event_dispositions(id, flow_id) VALUES(?, ?)`,
		EventRunID(f.ID, "trigger", "legacy"), f.ID); err != nil {
		t.Fatal(err)
	}
	clk.Set(old)
	if _, err := outbox.Enqueue(ctx, newTestEvent("pending", "fixture.event", events.Correlation{}, nil)); err != nil {
		t.Fatal(err)
	}
	clk.Set(now)

	check := func(eventID string, want bool) {
		t.Helper()
		var exists bool
		err := st.db.QueryRowContext(ctx, `SELECT EXISTS (
			SELECT 1 FROM flows_event_dispositions WHERE id=?
		)`, EventRunID(f.ID, "trigger", eventID)).Scan(&exists)
		if err != nil || exists != want {
			t.Fatalf("disposition for %s: exists=%v, want %v, err=%v", eventID, exists, want, err)
		}
	}
	if _, err := st.PruneHistory(ctx, now, 0); err != nil {
		t.Fatal(err)
	}
	check("old", false)
	check("pending", true)
	check("active", true)
	check("recent", true)
	check("legacy", true)
	if _, err := st.GetRun(ctx, EventRunID(f.ID, "trigger", "recent")); err != ErrNotFound {
		t.Fatalf("completed run survived pruning: %v", err)
	}
	admit("recent", now, RunPending)
	if _, err := st.GetRun(ctx, EventRunID(f.ID, "trigger", "recent")); err != ErrNotFound {
		t.Fatalf("duplicate event within the replay window recreated a run: %v", err)
	}

	pending, err := outbox.ListPending(ctx, 1)
	if err != nil || len(pending) != 1 {
		t.Fatalf("pending envelope: %v, %v", pending, err)
	}
	if err := outbox.Ack(ctx, pending[0].ID, now); err != nil {
		t.Fatal(err)
	}
	if _, err := outbox.PruneAcked(ctx, now.Add(-defaultOutboxMaxAge)); err != nil {
		t.Fatal(err)
	}
	if _, err := st.PruneHistory(ctx, time.Time{}, 0); err != nil {
		t.Fatal(err)
	}
	check("pending", false)
	check("legacy", true)
	clk.Advance(defaultOutboxMaxAge + time.Hour)
	if _, err := st.PruneHistory(ctx, time.Time{}, 0); err != nil {
		t.Fatal(err)
	}
	check("recent", false)
	check("legacy", false)
	check("active", true)
}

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

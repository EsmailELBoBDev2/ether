package reqmemo

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

// A memo serves its response for as long as the response runs, and a
// response that becomes a stream reads fresh from then on.
func TestMemoLivesForTheResponseAndEndsWhenItStreams(t *testing.T) {
	ctx := With(context.Background())
	value := 1
	load := func() (int, error) { return value, nil }
	if v, _ := Do(ctx, "k", load); v != 1 {
		t.Fatal(v)
	}
	value = 2
	if v, _ := Do(ctx, "k", load); v != 1 {
		t.Fatalf("one response read %d after 1", v)
	}
	if v, _ := Do(Detach(ctx), "k", load); v != 2 {
		t.Fatalf("a detached read served %d", v)
	}
	if Active(Detach(ctx)) {
		t.Fatal("a detached context still has a memo")
	}

	recorder := httptest.NewRecorder()
	w := Writer(ctx, recorder)
	w.(http.Flusher).Flush()
	if !recorder.Flushed {
		t.Fatal("the flush did not reach the writer below")
	}
	if v, _ := Do(ctx, "k", load); v != 2 {
		t.Fatalf("a stream read %d", v)
	}
	value = 3
	if v, _ := Do(ctx, "k", load); v != 3 {
		t.Fatalf("a stream kept %d", v)
	}
	if _, ok := Lookup[int](ctx, "k"); ok {
		t.Fatal("a stream remembered a value")
	}
	snap := WithPageSnapshot(ctx)
	if v, _ := Snapshot(snap, "k", load); v != 3 {
		t.Fatal(v)
	}
	value = 4
	if v, _ := Snapshot(snap, "k", load); v != 4 {
		t.Fatalf("a stream snapshot kept %d", v)
	}
	if Writer(context.Background(), recorder) != recorder {
		t.Fatal("a request without a memo got a wrapped writer")
	}
}

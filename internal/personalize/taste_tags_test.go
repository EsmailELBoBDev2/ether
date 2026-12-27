package personalize

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
)

func TestTasteTagsAreWorkedOutOncePerModel(t *testing.T) {
	h := newHarness(t, nil)
	u := &core.User{ID: 987}
	model := func(genre string) {
		ts := buildTaste(tasteInput{userID: u.ID, now: testNow, loc: time.UTC})
		ts.Genre = map[string]float64{genre: 0.8, "Horror": -0.5}
		h.e.mu.Lock()
		h.e.models[u.ID] = &userModel{user: *u, builtAt: testNow, taste: ts}
		h.e.mu.Unlock()
	}
	model("Drama")
	first := h.e.TasteTags(context.Background(), u)
	if !slices.Equal(first, []string{"drama"}) {
		t.Fatalf("tags = %v", first)
	}
	if again := h.e.TasteTags(context.Background(), u); &again[0] != &first[0] {
		t.Fatal("the same model was worked out again")
	}
	model("Comedy")
	if next := h.e.TasteTags(context.Background(), u); !slices.Equal(next, []string{"comedy"}) {
		t.Fatalf("a new model kept the old tags: %v", next)
	}
}

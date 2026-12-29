package playback

import (
	"bytes"
	"context"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
)

type deliveredAutoResolver struct {
	core.Resolver
	noted chan *core.User
}

func (r deliveredAutoResolver) RecordDeliveredRelease(core.RatingKey, string, string, string, core.Release, bool, string) {
}
func (r deliveredAutoResolver) RecordDeliveredAuto(_ context.Context, req core.ResolveRequest, _ *core.Resolution) {
	r.noted <- req.User
}

// The bytes of a picture go out while the database doesn't say which languages
// the viewer wants. What was played is noted when it answers.
func TestAPictureDoesNotWaitForTheNoteOfItsRelease(t *testing.T) {
	const size = 100_000
	h := newHarness(t, []*fakeRelease{mkv("A", size, 100*time.Second)}, []string{"A"})
	noted := make(chan *core.User, 1)
	h.m.deps.Resolver = deliveredAutoResolver{Resolver: h.resolver, noted: noted}
	ps := h.prepare(owner, movieKey, "c1")
	answer := make(chan struct{})
	h.m.deps.ResolveViewerLanguages = func(ctx context.Context, u *core.User) *core.User {
		select {
		case <-answer:
		case <-ctx.Done():
		}
		cp := *u
		cp.AudioLanguages = []string{"fi"}
		return &cp
	}
	srv := directPlayServer(t, h.m, ps.ID)
	got := make(chan bool, 1)
	go func() {
		resp, body, err := get(t, srv.URL, nil)
		got <- err == nil && resp.StatusCode == 200 && bytes.Equal(body, expected("A", 0, size))
	}()
	select {
	case ok := <-got:
		if !ok {
			t.Fatal("the file did not arrive whole")
		}
	case <-time.After(30 * time.Second):
		close(answer)
		t.Fatal("the file waits for the viewer's languages")
	}
	if len(noted) != 0 {
		t.Fatal("noted before the languages were known")
	}
	close(answer)
	if u := <-noted; len(u.AudioLanguages) != 1 || u.AudioLanguages[0] != "fi" {
		t.Fatalf("noted with languages %v", u.AudioLanguages)
	}
}

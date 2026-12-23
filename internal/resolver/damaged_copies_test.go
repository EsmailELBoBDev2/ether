package resolver

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
)

// copyHealth is a news server whose copies answer after a set time. A copy
// without an entry is fine and answers at once.
type copyHealth struct {
	mu      sync.Mutex
	copies  map[string]copyState
	checked []string
	active  int
	most    int
}

type copyState struct {
	after  time.Duration
	hidden bool // its files have to be identified first
	err    error
}

func (h *copyHealth) Check(ctx context.Context, nzb []byte) (bool, error) {
	id := strings.TrimPrefix(string(nzb), "nzb:")
	h.mu.Lock()
	state := h.copies[id]
	h.checked = append(h.checked, id)
	h.active++
	h.most = max(h.most, h.active)
	h.mu.Unlock()
	defer func() {
		h.mu.Lock()
		h.active--
		h.mu.Unlock()
	}()
	// The real check runs its steps in contexts of their own.
	step, cancel := context.WithCancel(ctx)
	defer cancel()
	select {
	case <-time.After(state.after):
		return state.err == nil, state.err
	case <-step.Done():
		if state.hidden {
			return false, fmt.Errorf("%w: %w", core.ErrSourceLayoutUnknown, step.Err())
		}
		return false, step.Err()
	}
}

// press starts one Play and reports what the news server had to do for it.
func (h *copyHealth) press(t *testing.T, s *Service, language bool) (res *core.Resolution, checked []string, most int, took time.Duration, err error) {
	t.Helper()
	h.mu.Lock()
	h.checked, h.most = nil, 0
	h.mu.Unlock()
	ctx, cancel := context.WithTimeout(core.WithExplicitPlay(t.Context()), 18*time.Second)
	defer cancel()
	if language {
		ctx, _ = core.WithAudioSearch(ctx, nil)
	}
	start := time.Now()
	res, err = s.Resolve(ctx, core.ResolveRequest{Title: matrixTitle(), Client: webCaps()})
	took = time.Since(start)
	synctest.Wait()
	h.mu.Lock()
	defer h.mu.Unlock()
	return res, h.checked, h.most, took, err
}

// A check that reaches its own limit is not a viewer who left. Play goes on
// to the best copy that nothing speaks against.
func TestPlayGoesOnAfterHiddenCopiesReachTheirTimeLimit(t *testing.T) {
	for _, language := range []bool{false, true} {
		t.Run(fmt.Sprintf("language=%v", language), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := &copyHealth{copies: map[string]copyState{
					"source00": {after: time.Minute, hidden: true},
					"source01": {after: time.Minute, hidden: true},
					"source02": {after: time.Minute},
				}}
				s := New(&fakeIndexer{releases: continuationReleases(3)}, h, nil, testCfg(), Options{HealthTTL: -1})
				defer s.Close()
				res, _, _, _, err := h.press(t, s, language)
				if err != nil {
					t.Fatalf("Play stopped although a copy could be opened: %v", err)
				}
				assertUnverifiedPlay(t, s, res, "source02")
			})
		})
	}
}

package wasm

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
)

func TestKeepHotFacts(t *testing.T) {
	for _, mode := range []string{"rank", "condition"} {
		t.Run(mode, func(t *testing.T) {
			p, err := testEngine(t).LoadJS("test.keep", "1", hotJS, nil, Limits{})
			if err != nil {
				t.Fatal(err)
			}
			defer p.Close()
			keep, play := core.WithKeptBackground(t.Context()), core.WithExplicitPlay(t.Context())
			a := Candidate{ReleaseID: "same", Facts: json.RawMessage(`{"resolution":720,"group":"A"}`)}
			b := Candidate{ReleaseID: "same", Facts: json.RawMessage(`{"resolution":2160,"group":"B"}`)}
			build := p.keepHot.makeFn
			built := make(chan bool, 1)
			p.keepHot.makeFn = func(ctx context.Context) (instance, error) {
				_, limited := ctx.Deadline()
				built <- limited
				return build(ctx)
			}
			call := func(ctx context.Context, c Candidate, want bool) Outcome {
				t.Helper()
				if mode == "rank" {
					c.Facts = json.RawMessage(`{"counting":true}`)
					scores, out, err := p.RankBatch(ctx, []Candidate{c}, nil)
					if err != nil || len(scores) != 1 || want && scores[0] != 1 {
						t.Fatal(scores, out, err)
					}
					return out
				}
				ok, out, err := p.CondMatch(ctx, c, "is", json.RawMessage(`"B"`))
				if err != nil || ok != want {
					t.Fatal(ok, out, err)
				}
				return out
			}
			if out := call(keep, a, false); out.Status != StatusTimeout || out.SlowCandidates != 1 {
				t.Fatal("cold call", out)
			}
			if <-built {
				t.Fatal("cold build inherited candidate deadline")
			}
			if out := call(play, b, true); out.Status != StatusOK || out.MemoHits != 0 {
				t.Fatal("Play", out)
			}
			in, err := p.keepHot.get(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			p.keepHot.put(in, true)
			if out := call(keep, b, true); out.Status != StatusOK || out.SlowCandidates != 0 || out.MemoHits != 0 {
				t.Fatal("warm retry", out)
			}
			if len(built) != 0 {
				t.Fatal("repeated build")
			}
		})
	}
}

func TestKeepHotLease(t *testing.T) {
	p, err := testEngine(t).LoadJS("test.keep", "1", hotJS, nil, Limits{})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	ctx := core.WithKeptBackground(t.Context())
	if _, _, err := p.hotInstance(ctx, "rank_key", time.Minute); err == nil {
		t.Fatal("cold call acquired an instance")
	}
	in, id, err := p.keepHot.getForRoute(ctx, "rank_key")
	if err == nil {
		defer p.hotFor(ctx).putLease(in, id, true)
	}
	if err != nil || p.hot.snapshot().InUse != 0 {
		t.Fatal("Keep holds playback instance", err)
	}
}

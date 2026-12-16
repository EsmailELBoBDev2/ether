package plugins

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/plugins/wasm"
)

func TestKeepPluginHealth(t *testing.T) {
	for _, mode := range []string{"crash", "retry", "timeout", "recovery"} {
		t.Run(mode, func(t *testing.T) {
			e := newTestEnv(t)
			now := time.Unix(1800000000, 0)
			e.m.now = func() time.Time { return now }
			rec := e.installHello(t, "1.0.0")
			ctx := core.WithKeptBackground(t.Context())
			if mode == "recovery" {
				e.m.recordFailure(t.Context(), rec.ID, "prior", false)
				now = now.Add(time.Hour)
			}
			before, _ := e.m.HealthOf(ctx, rec.ID)
			seen := false
			e.fake.routes["/stream/"] = func(Request) (Response, error) {
				seen = true
				switch mode {
				case "crash":
					return Response{}, errors.New("failure")
				case "retry":
					return Response{Status: 503}, nil
				case "timeout":
					return Response{}, context.DeadlineExceeded
				}
				return Response{Status: 200}, nil
			}
			_, err := e.m.Call(ctx, rec.ID, Request{Method: "GET", Path: "/stream/movie/tt123.json"})
			after, _ := e.m.HealthOf(ctx, rec.ID)
			if !seen || before.Status != after.Status || before.Restarts != after.Restarts || len(after.Failures) != len(before.Failures) || before.Slow != after.Slow || !after.NextRetry.Equal(before.NextRetry) {
				t.Fatalf("called=%v err=%v before=%+v after=%+v", seen, err, before, after)
			}
		})
	}
}

func TestKeepFirstSettings(t *testing.T) {
	for _, first := range []string{"Keep", "Play"} {
		t.Run(first, func(t *testing.T) {
			e := newTestEnv(t)
			r := e.installHello(t, "1.0.0")
			if _, err := e.m.Configure(t.Context(), r.ID, map[string]any{"greeting": "ready"}); err != nil {
				t.Fatal(err)
			}
			e.m.closeRuntime(r.ID)
			eng := wasm.NewEngine(nil)
			defer eng.Close()
			e.m.RegisterRuntime("hosted", func(inst Installed) (Runtime, error) {
				inst.Files = func(string) ([]byte, bool) {
					return []byte(`let value="missing"; globalThis.handle = req => {
 if (req.path === "/ether/configure") { value=req.body.greeting; return {status:200,body:{}}; }
 return {status:200,body:value}; };`), true
				}
				return HostedRuntimeFactory(eng)(inst)
			})
			defer e.m.closeRuntime(r.ID)
			keep, play := core.WithKeptBackground(t.Context()), core.WithExplicitPlay(t.Context())
			if first == "Play" {
				keep, play = play, keep
			}
			for _, ctx := range []context.Context{keep, play, keep, play} {
				resp, err := e.m.Call(ctx, r.ID, Request{Method: "GET", Path: "/ether/health"})
				if err != nil || string(resp.Body) != `"ready"` {
					t.Fatalf("keep=%t: %s %v", core.KeepWork(ctx), resp.Body, err)
				}
			}
		})
	}
}

func TestKeepTunnelAdmission(t *testing.T) {
	e := newTestEnv(t)
	rec := e.installHello(t, "1.0.0")
	e.m.closeRuntime(rec.ID)
	opened := false
	e.m.RegisterRuntime("hosted", func(inst Installed) (Runtime, error) { opened = true; return e.fake.open(inst) })
	e.m.SetSidecarState(func(Record) (bool, bool) { return true, true })
	ctx := core.WithKeptBackground(t.Context())
	req := Request{Method: "GET", Path: "/ether/health"}
	before, err := e.m.store.calls(t.Context(), rec.ID, 20)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = e.m.Call(ctx, rec.ID, req); !errors.Is(err, core.ErrSourceUnavailable) {
		t.Error(err)
	}
	if _, _, err = e.m.CallStream(ctx, rec.ID, req); !errors.Is(err, core.ErrSourceUnavailable) {
		t.Error(err)
	}
	after, err := e.m.store.calls(t.Context(), rec.ID, 20)
	if err != nil || len(after) != len(before) || opened {
		t.Fatal("opened or recorded a tunnel call", err)
	}
	resp, err := e.m.Call(core.WithExplicitPlay(t.Context()), rec.ID, req)
	if err != nil || resp.Status != 200 || !opened {
		t.Fatal("Play", resp.Status, err)
	}
}

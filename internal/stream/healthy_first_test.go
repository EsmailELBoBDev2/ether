package stream

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/usenet"
	"github.com/braedonsaunders/ether/internal/usenet/nntptest"
)

// The pipe server sends one reply per exchange. Count actual commands
// across batches and replies on each connection after the warmup.
type checkWire struct {
	net.Conn
	active            *atomic.Bool
	lines             *atomic.Int32
	commands, replies int
	t                 *testing.T
}

func (c *checkWire) Write(p []byte) (int, error) {
	if c.active.Load() && bytes.HasPrefix(p, []byte("STAT ")) {
		n := bytes.Count(p, []byte("STAT "))
		if c.commands == 0 {
			c.lines.Add(1)
		}
		c.commands += n
		if c.commands > 3 {
			c.t.Errorf("%d STATs on one warm connection, want at most three", c.commands)
		}
	}
	return c.Conn.Write(p)
}

func (c *checkWire) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if c.active.Load() && bytes.HasPrefix(p[:n], []byte("223 ")) {
		c.replies++
		// The initial share allows at most five STAT lines. Nine are
		// warm and at most three serve the plan and header reads.
		// The sixth must start before any line answers twice.
		if lines := c.lines.Load(); c.replies == 2 && lines < 6 {
			c.t.Errorf("second reply with only %d STAT lines active", lines)
		}
	}
	return n, err
}

// Measure a healthy first copy both by itself and with four more candidates.
// Simulate a distant provider. The in-memory server charges for USER, PASS
// and each article command. The dial also includes TLS and the greeting.
func TestHealthyFirstCopyAtDistance(t *testing.T) {
	const exchange = 60 * time.Millisecond
	for _, tc := range []struct {
		slots   int
		refused bool
	}{{10, false}, {30, false}, {10, true}, {30, true}} {
		slots := tc.slots
		for _, warm := range []bool{false, true} {
			t.Run(fmt.Sprintf("%d/refused=%t/warm=%t", slots, tc.refused, warm), func(t *testing.T) {
				measure := func(checks int) (depth int) {
					synctest.Test(t, func(t *testing.T) {
						srv := nntptest.Start(t, nntptest.Options{Pipe: true, Username: "user", Password: "pass", Latency: exchange, MaxConns: slots})
						rel, err := srv.Post(map[string][]byte{"movie.mkv": mkvBytes(1, 1_000_000)}, 10_000, nntptest.PostOptions{})
						if err != nil {
							t.Fatal(err)
						}
						providers := []config.UsenetProvider{srv.Provider("news", slots)}
						if tc.refused {
							providers[0].Priority = 1
							providers = append([]config.UsenetProvider{{ID: "first", Host: "first.invalid", Port: 119, Enabled: true, Connections: 1}}, providers...)
						}
						var active atomic.Bool
						var lines atomic.Int32
						f := usenet.New(providers[:1], usenet.Options{BackoffMin: time.Minute, FailThreshold: 1, MinIdle: -1, KeepAlive: -1, Retries: -1, DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
							if addr == "first.invalid:119" {
								time.Sleep(exchange)
								return nil, &net.OpError{Op: "dial", Net: network, Err: syscall.ECONNREFUSED}
							}
							time.Sleep(3 * exchange)
							conn, err := srv.Dial(ctx, network, addr)
							if err != nil || !warm || slots != 10 || checks != 5 {
								return conn, err
							}
							return &checkWire{Conn: conn, active: &active, lines: &lines, t: t}, nil
						}})
						defer f.Close()
						if tc.refused {
							// Put the first provider in backoff before the press.
							// Add the other without warming any of its connections.
							if _, err := f.Body(t.Context(), rel.Files[0].Segments[0].MessageID, nil, core.PriorityLive); err == nil {
								t.Fatal("first provider should refuse the connection")
							}
							if f.HasServingProvider() {
								t.Fatal("first provider did not enter backoff")
							}
							f.Update(providers)
						}
						e := New(f, nil, Options{HealthSamples: 12}, nil)
						defer e.Close()
						if warm {
							var ids []string
							for _, seg := range rel.Files[0].Segments {
								ids = append(ids, seg.MessageID)
							}
							if err := f.StatStream(t.Context(), ids, func(string, bool) bool { return true }); err != nil {
								t.Fatal(err)
							}
						}
						ctx := core.WithSourceProgress(core.WithExplicitPlay(t.Context()), &core.SourceProgress{Checks: checks})
						before := srv.Stats().Accepted
						active.Store(true)
						pressed := time.Now()
						if ok, err := e.Check(ctx, rel.NZB); !ok || err != nil {
							t.Fatalf("check: %v, %v", ok, err)
						}
						check := time.Since(pressed)
						if warm && slots == 10 && checks == 5 && lines.Load() < 7 {
							t.Errorf("20 STATs need at least seven lines, got %d", lines.Load())
						}
						depth = e.HealthTimings().StatDepth
						if b, err := f.Body(t.Context(), rel.Files[0].Segments[0].MessageID, nil, core.PriorityLive); err != nil || len(b) == 0 {
							t.Fatalf("opening: %v", err)
						}
						first := time.Since(pressed)
						t.Logf("width %d: check %v first %v dials %d", checks, check, first, srv.Stats().Accepted-before)
					})
					return
				}
				// StatDepth is the most questions assigned together to a
				// worker. These 20 STATs fit in batches of three on nine
				// warm lines, or five on the four initial cold workers.
				single, shared := measure(0), measure(5)
				limit := single
				if slots == 10 && !warm {
					limit = 5
				}
				if single == 0 || shared == 0 || shared > limit {
					t.Errorf("STAT batch alone %d, shared %d, want at most %d shared", single, shared, limit)
				}
			})
		}
	}
}

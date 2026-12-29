package stream

import (
	"context"
	"fmt"
	"net"
	"testing"
	"testing/synctest"
	"time"

	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/usenet"
	"github.com/braedonsaunders/ether/internal/usenet/nntptest"
)

// Measure a healthy first copy both by itself and with four more candidates.
// Simulate a distant provider. The in-memory server charges for USER, PASS
// and each article command. The dial also includes TLS and the greeting.
func TestHealthyFirstCopyAtDistance(t *testing.T) {
	const exchange = 60 * time.Millisecond
	for _, slots := range []int{10, 30} {
		for _, warm := range []bool{false, true} {
			t.Run(fmt.Sprintf("%d/warm=%t", slots, warm), func(t *testing.T) {
				measure := func(checks int) (check, first time.Duration) {
					synctest.Test(t, func(t *testing.T) {
						srv := nntptest.Start(t, nntptest.Options{Pipe: true, Username: "user", Password: "pass", Latency: exchange, MaxConns: slots})
						rel, err := srv.Post(map[string][]byte{"movie.mkv": mkvBytes(1, 1_000_000)}, 10_000, nntptest.PostOptions{})
						if err != nil {
							t.Fatal(err)
						}
						f := usenet.New([]config.UsenetProvider{srv.Provider("news", slots)}, usenet.Options{MinIdle: -1, KeepAlive: -1, Retries: -1, DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
							time.Sleep(3 * exchange)
							return srv.Dial(ctx, network, addr)
						}})
						defer f.Close()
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
						pressed := time.Now()
						if ok, err := e.Check(ctx, rel.NZB); !ok || err != nil {
							t.Fatalf("check: %v, %v", ok, err)
						}
						check = time.Since(pressed)
						if b, err := f.Body(t.Context(), rel.Files[0].Segments[0].MessageID, nil, core.PriorityLive); err != nil || len(b) == 0 {
							t.Fatalf("opening: %v", err)
						}
						first = time.Since(pressed)
						t.Logf("width %d: check %v first %v dials %d", checks, check, first, srv.Stats().Accepted-before)
					})
					return
				}
				check, first := measure(0)
				c, b := measure(5)
				if c > check || b > first {
					t.Errorf("other candidates delayed the first copy: check %v -> %v, first %v -> %v", check, c, first, b)
				}
			})
		}
	}
}

package debrid

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// Leave each one-byte response open until its caller drains it. With
// no wall clock or real network a parked fifth request is observable.
func TestStreamingTransportWaitsForReuse(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const addr = "media.invalid:80"
		c := newConnCap(defaultHostConnections)
		var dials, sweeps atomic.Int32
		transport := func() *http.Transport {
			tr := newStreamingTransport(c)
			tr.Proxy = nil
			tr.DialContext = c.wrap(func(context.Context, string, string) (net.Conn, error) {
				dials.Add(1)
				client, server := net.Pipe()
				go func() {
					defer server.Close()
					br := bufio.NewReader(server)
					for {
						req, err := http.ReadRequest(br)
						if err != nil {
							return
						}
						req.Body.Close()
						if _, err := io.WriteString(server, "HTTP/1.1 200 OK\r\nContent-Length: 1\r\n\r\nx"); err != nil {
							return
						}
					}
				}()
				return client, nil
			})
			return tr
		}
		primary, hedge := transport(), transport()
		defer primary.CloseIdleConnections()
		defer hedge.CloseIdleConnections()
		c.closeIdle = func() {
			sweeps.Add(1)
			primary.CloseIdleConnections()
			hedge.CloseIdleConnections()
		}
		request := func(ctx context.Context, tr *http.Transport) (*http.Response, error) {
			r, err := http.NewRequestWithContext(ctx, "GET", "http://"+addr+"/movie", nil)
			if err != nil {
				return nil, err
			}
			return tr.RoundTrip(r)
		}
		open := func(tr *http.Transport) io.ReadCloser {
			t.Helper()
			r, err := request(t.Context(), tr)
			if err != nil {
				t.Fatal(err)
			}
			return r.Body
		}
		drain := func(body io.ReadCloser) {
			t.Helper()
			defer body.Close()
			if n, err := io.Copy(io.Discard, body); err != nil || n != 1 {
				t.Fatalf("read %d: %v", n, err)
			}
		}
		var held []io.ReadCloser
		for range defaultHostConnections {
			held = append(held, open(primary))
		}
		ctx, cancel := context.WithCancel(t.Context())
		result := make(chan error, 1)
		go func() {
			r, err := request(ctx, primary)
			if r != nil {
				r.Body.Close()
			}
			result <- err
		}()
		synctest.Wait()
		cancel()
		if err := <-result; !errors.Is(err, context.Canceled) {
			t.Fatalf("waiting request: %v", err)
		}
		if sweeps.Load() != 0 {
			t.Fatal("surplus dial asked to drop reusable connections")
		}
		for _, body := range held {
			drain(body)
		}
		synctest.Wait()
		drain(open(primary))
		if dials.Load() != defaultHostConnections {
			t.Fatalf("redial after cancellation: %d", dials.Load())
		}
		// The other transport still has to ask the full pool for space.
		active := open(hedge)
		synctest.Wait()
		if sweeps.Load() != 1 || c.inUse(addr) != 1 {
			t.Fatalf("hedge: sweeps=%d open=%d", sweeps.Load(), c.inUse(addr))
		}
		drain(active)
		// The sweep runs on both transports and may also close the
		// returning hedge. Leave an idle socket for the reduced case.
		drain(open(hedge))
		synctest.Wait()
		if c.inUse(addr) != 1 {
			t.Fatal("expected one idle hedge connection")
		}
		c.reduce(addr)
		active = open(primary)
		synctest.Wait()
		if c.inUse(addr) != 1 {
			t.Fatalf("reduced host: open=%d", c.inUse(addr))
		}
		drain(active)
	})
}

// The limit counts connections. A multiplexed connection can still
// carry more open responses than the HTTP/1 dial budget.
func TestStreamingTransportMultiplexesAtCap(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		<-release
	}))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	defer srv.Close()
	defer close(release)
	c := newConnCap(1)
	tr := newStreamingTransport(c)
	tr.Proxy = nil
	tr.TLSClientConfig = srv.Client().Transport.(*http.Transport).TLSClientConfig.Clone()
	tr.DialContext = c.wrap((&net.Dialer{}).DialContext)
	defer tr.CloseIdleConnections()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	for range 2 {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL, nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := tr.RoundTrip(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.ProtoMajor != 2 || c.inUse(srv.Listener.Addr().String()) != 1 {
			t.Fatalf("expected one multiplexed connection, got %s and %d sockets", resp.Proto, c.inUse(srv.Listener.Addr().String()))
		}
	}
}

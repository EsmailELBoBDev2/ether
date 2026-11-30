package egress

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"testing"
	"time"
)

func TestEnvironmentProxyBypass(t *testing.T) {
	// net/http caches the environment proxy on first use in a process.
	if os.Getenv("ETHER_TEST_ENVIRONMENT_PROXY") != "1" {
		t.Setenv("ETHER_TEST_ENVIRONMENT_PROXY", "1")
		t.Setenv("HTTP_PROXY", "http://proxy.example:8080")
		t.Setenv("HTTPS_PROXY", "http://proxy.example:8443")
		t.Setenv("NO_PROXY", "environment.example")
		t.Setenv("REQUEST_METHOD", "")
		cmd := exec.Command(os.Args[0], "-test.run=^TestEnvironmentProxyBypass$")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("proxy test subprocess: %v\n%s", err, out)
		}
		return
	}

	Set(Policy{Bypass: []string{".Owner.Example."}})
	for raw, want := range map[string]string{
		"http://owner.example/":          "",
		"https://sub.owner.example:443/": "",
		"http://environment.example/":    "",
		"https://environment.example/":   "",
		"http://not-owner.example/":      "http://proxy.example:8080",
		"https://ordinary.example/":      "http://proxy.example:8443",
		"http://192.168.0.42/":           "http://proxy.example:8080",
	} {
		req, err := http.NewRequest(http.MethodGet, raw, nil)
		if err != nil {
			t.Fatal(err)
		}
		u, err := ProxyFunc(CapDirect)(req)
		got := ""
		if u != nil {
			got = u.String()
		}
		if err != nil || got != want {
			t.Errorf("%s: proxy = %q, err = %v, want %q", raw, got, err, want)
		}
	}
}

func TestRouteMatrix(t *testing.T) {
	var hits int
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		w.WriteHeader(http.StatusNoContent)
	}))
	defer proxy.Close()
	u, err := url.Parse(proxy.URL)
	if err != nil {
		t.Fatal(err)
	}
	prev := Current()
	t.Cleanup(func() { Set(prev) })

	Set(Policy{Enabled: true, Proxy: u, Indexers: true, Stremio: true, LiveTV: true, Debrid: true, Usenet: true})
	if err := get(CapIndexers, "http://indexer.example/search"); err != nil {
		t.Fatal(err)
	}
	if hits != 1 {
		t.Fatalf("indexer hits %d", hits)
	}
	if err := get(CapLiveTV, "http://provider.example/live"); err != nil {
		t.Fatal(err)
	}
	if hits != 2 {
		t.Fatalf("Live TV hits %d", hits)
	}
	before := hits
	_ = get(CapDirect, "http://indexer.example/plex")
	_ = get(CapMetadata, "http://indexer.example/meta")
	if hits != before {
		t.Fatalf("direct or metadata used the proxy: %d -> %d", before, hits)
	}

	// Live TV alone through the proxy; add-ons stay direct.
	Set(Policy{Enabled: true, Proxy: u, LiveTV: true})
	if err := get(CapLiveTV, "http://provider.example/live"); err != nil {
		t.Fatal(err)
	}
	_ = get(CapStremio, "http://indexer.example/addon")
	if hits != before+1 {
		t.Fatalf("Live TV-only route hits %d, want %d", hits, before+1)
	}
	before = hits

	Set(Policy{Enabled: true, Proxy: u, Metadata: true})
	if err := get(CapMetadata, "http://indexer.example/meta"); err != nil {
		t.Fatal(err)
	}
	if hits != before+1 {
		t.Fatalf("metadata opt-in hits %d", hits)
	}

	local := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer local.Close()
	before = hits
	if err := get(CapIndexers, local.URL); err != nil {
		t.Fatal(err)
	}
	if hits != before {
		t.Fatal("loopback was proxied")
	}
}

func TestFailClosedDoesNotDialDirect(t *testing.T) {
	prev := Current()
	t.Cleanup(func() { Set(prev) })
	Set(Policy{Enabled: true, Indexers: true})
	err := get(CapIndexers, "http://indexer.example/search")
	if !errors.Is(err, ErrNotConfigured) {
		t.Fatalf("err %v, want not configured", err)
	}
}

func get(cap Capability, raw string) error {
	c := Client(cap, time.Second)
	resp, err := c.Get(raw)
	if resp != nil {
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
	}
	return err
}

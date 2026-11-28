package cardigann

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"testing"

	"github.com/braedonsaunders/ether/internal/safefetch"
)

func TestRedirectDropsCredentialsAndRefusesNonPublicTarget(t *testing.T) {
	var gotKey, gotAuth, gotCustom, gotMethod, gotBody string
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotKey = r.Header.Get("X-Api-Key")
		gotAuth = r.Header.Get("Authorization")
		gotCustom = r.Header.Get("X-Private")
		gotMethod = r.Method
		b, _ := io.ReadAll(r.Body)
		gotBody = string(b)
		w.WriteHeader(http.StatusOK)
	}))
	defer other.Close()

	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+"/x", http.StatusTemporaryRedirect)
	}))
	defer site.Close()

	// Cross-host redirect to another host on loopback/private address is refused by default.
	siteURL, _ := url.Parse(site.URL)
	otherURL, _ := url.Parse(other.URL)
	s := newHTTPSession(&Definition{Name: "t"}, siteURL, nil, nil, nil)
	_, err := s.do(context.Background(), request{
		method:  http.MethodPost,
		url:     site.URL,
		raw:     "user=a&pass=b",
		headers: http.Header{"X-Api-Key": {"SECRET"}, "Authorization": {"Bearer tok"}, "X-Private": {"synthetic"}},
		follow:  true,
	})
	if !errors.Is(err, safefetch.ErrBlocked) {
		t.Fatalf("redirect to %s: err = %v, want safefetch.ErrBlocked", otherURL.Host, err)
	}

	// When a cross-host redirect target is allowed, credentials and POST body are dropped.
	guard := &safefetch.Guard{
		LookupIP: func(context.Context, string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("192.0.2.12")}, nil
		},
		Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, network, otherURL.Host)
		},
	}
	allowed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://redirect.test:"+otherURL.Port()+"/x", http.StatusTemporaryRedirect)
	}))
	defer allowed.Close()
	s.origin, _ = url.Parse(allowed.URL)
	s.publicClient = guard.Client(&http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }})
	_, err = s.do(context.Background(), request{
		method:  http.MethodPost,
		url:     allowed.URL,
		raw:     "user=a&pass=b",
		headers: http.Header{"X-Api-Key": {"SECRET"}, "Authorization": {"Bearer tok"}, "X-Private": {"synthetic"}},
		follow:  true,
	})
	if err != nil {
		t.Fatalf("allowed redirect failed: %v", err)
	}
	if gotKey != "" || gotAuth != "" || gotCustom != "" {
		t.Fatal("cross-origin redirect forwarded private headers")
	}
	if gotMethod != http.MethodGet || gotBody != "" {
		t.Fatalf("cross-host redirect forwarded POST body: method=%q body=%q", gotMethod, gotBody)
	}
}

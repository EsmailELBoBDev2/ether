package plextv

import (
	"bytes"
	"context"
	"encoding/xml"
	"log/slog"
	"net"
	"slices"
	"strings"
	"testing"

	"github.com/braedonsaunders/ether/internal/config"
)

// With remote access off, servers.xml has no address, so plex.tv pairs the
// port with the request's source IP. An Ether behind the same public IP as a
// real PMS on the same account must register its configured public port,
// not the listener port, or it claims the other server's address and port.
func TestRegistrarRegistersPublicPortWithoutRemoteAccess(t *testing.T) {
	for _, tc := range []struct {
		name       string
		publicPort int
		customURL  string
		envURL     string
		want       string
	}{
		{name: "configured public port", publicPort: 32450, want: "32450"},
		{name: "no configured public port"},
		{name: "custom URL", customURL: "https://plex.example.test:8443", want: "32400"},
		{name: "environment public URL", envURL: "https://plex.example.test:8443", want: "8443"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(config.PublicURLEnv, tc.envURL)
			f := newFakePlexTV(t, testMachineID)
			f.addUser("server-token-42", owner())
			cfg := testConfig()
			cfg.Plex.Token, cfg.Plex.Claimed = "server-token-42", true
			cfg.Server.Port = 32400
			cfg.Plex.RemoteAccess, cfg.Plex.UseUPnP = false, false
			cfg.Plex.PublicPort = tc.publicPort
			if tc.customURL != "" {
				cfg.Plex.CustomURLs = []string{tc.customURL}
			}
			r, err := NewRegistrar(RegistrarOptions{
				Config: &memConfig{cfg: cfg}, Client: newServerClient(t, f),
				Mapper: &fakeMapper{}, WAN: &fakeWAN{ip: "203.0.113.9"},
				LAN: func() ([]net.IP, error) { return []net.IP{net.ParseIP("10.42.1.251")}, nil },
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := r.PublishNow(context.Background()); err != nil {
				t.Fatal(err)
			}
			if len(f.registered) != 1 {
				t.Fatalf("registrations = %d, want 1", len(f.registered))
			}
			var body struct {
				Server struct {
					Address string `xml:"address,attr"`
					Port    string `xml:"port,attr"`
				} `xml:"Server"`
			}
			if err := xml.Unmarshal([]byte(f.registered[0]), &body); err != nil {
				t.Fatal(err)
			}
			if body.Server.Port != tc.want || body.Server.Address != "" {
				t.Fatalf("registered address=%q port=%q, want no address and port %q", body.Server.Address, body.Server.Port, tc.want)
			}
			if err := r.Status().RegisterError; err != "" {
				t.Fatalf("unexpected registration error: %s", err)
			}
			if n := f.count("PUT /api/servers/"); n != 0 {
				t.Fatalf("connectivity check requested %d times with remote access off", n)
			}
			if n := f.count("DELETE "); n != 0 {
				t.Fatalf("publishing deleted %d device records", n)
			}
		})
	}
}

func TestRegistrarAcceptsNoPortRegistration422(t *testing.T) {
	t.Setenv(config.PublicURLEnv, "")
	f := newFakePlexTV(t, testMachineID)
	f.addUser("server-token-42", owner())
	cfg := testConfig()
	cfg.Plex.Token, cfg.Plex.Claimed = "server-token-42", true
	cfg.Plex.RemoteAccess, cfg.Plex.UseUPnP, cfg.Plex.PublicPort = false, false, 0
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	client, err := New(Options{BaseURL: f.srv.URL, Identity: ServerIdentity(cfg, ""), Logger: logger})
	if err != nil {
		t.Fatal(err)
	}
	const peerURI = "http://192.168.1.9:32400"
	r, err := NewRegistrar(RegistrarOptions{
		Config: &memConfig{cfg: cfg}, Client: client, Logger: logger,
		Mapper: &fakeMapper{}, WAN: &fakeWAN{},
		LAN:      func() ([]net.IP, error) { return []net.IP{net.ParseIP("192.168.1.5")}, nil },
		PeerURIs: func() []string { return []string{peerURI} },
	})
	if err != nil {
		t.Fatal(err)
	}
	r.SetLibrarySections([]LibrarySection{{Key: 1, Title: "Movies", Type: "movie", UUID: "movies-uuid"}})

	if err := r.CheckPlexReachability(context.Background()); err != nil {
		t.Fatal(err)
	}
	if st := r.Status(); st.RegisterError != "" || !st.Listed || !slices.Contains(st.PublishedURIs, peerURI) {
		t.Fatalf("unexpected publication status: %+v", st)
	}
	logText := logs.String()
	if !strings.Contains(logText, "path=/servers.xml status=422") || strings.Contains(logText, "registration failed") {
		t.Fatalf("expected a 422 without a registration failure log, got:\n%s", logText)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.registered) != 1 || strings.Contains(f.registered[0], " port=") ||
		!strings.Contains(f.registered[0], `localAddresses="192.168.1.5,192.168.1.9"`) ||
		!strings.Contains(f.registered[0], `<Directory key="1"`) {
		t.Fatalf("unexpected registration body: %v", f.registered)
	}
	if !slices.Contains(f.published, peerURI) || f.connectivity != 0 {
		t.Fatalf("unexpected device URIs %v or connectivity reports %d", f.published, f.connectivity)
	}
}

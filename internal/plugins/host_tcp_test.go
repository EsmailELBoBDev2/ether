package plugins

import (
	"encoding/json"
	"net/netip"
	"testing"
)

func TestTCPDestinationApproval(t *testing.T) {
	if operatorTCPApproved([]string{"directory.example.com"}, "directory.example.com:636") {
		t.Fatal("a host without a port must not grant TCP")
	}
	if operatorTCPApproved([]string{"directory.example.com:389"}, "directory.example.com:636") {
		t.Fatal("a grant covered a different port")
	}

	access := tcpAccess{operatorHosts: []string{"192.168.1.20:636", "127.0.0.1:636", "[fd00:ec2::254]:636"}}
	cases := []struct {
		address, resolved string
		allowed           bool
	}{
		{"directory.example.com:636", "192.168.1.20", true},
		{"directory.example.com:389", "192.168.1.20", false},
		{"directory.example.com:636", "127.0.0.1", false},
		{"directory.home.arpa:636", "169.254.169.254", false},
		{"directory.home.arpa:636", "fd00:ec2::254", false},
		{"169.254.169.254:636", "169.254.169.254", false},
		{"[fd00:ec2::254]:636", "fd00:ec2::254", true},
		{"127.0.0.1:636", "127.0.0.1", true},
		{"127.0.0.1:389", "127.0.0.1", false},
	}
	for _, tc := range cases {
		if got := access.allowsIP(tc.address, netip.MustParseAddr(tc.resolved)); got != tc.allowed {
			t.Errorf("allowsIP(%q, %q) = %t, want %t", tc.address, tc.resolved, got, tc.allowed)
		}
	}
}

func TestTCPPermissionRequiresConsentAndExplicitInsecureSetting(t *testing.T) {
	old := &TCPPermission{Destinations: []string{"directory.example.com:389"}}
	new := &TCPPermission{Destinations: []string{"directory.example.com:636"}, InsecureSetting: "insecure"}
	if !tcpPermissionIncreased(old, new) {
		t.Fatal("new destination and TLS setting did not require consent")
	}
	defaultOn := json.RawMessage(`{"fields":[{"key":"insecure","kind":"bool","default":true}]}`)
	if validateTCPSettings(new, defaultOn) == nil {
		t.Fatal("a default-on insecure setting was accepted")
	}
	defaultOff := json.RawMessage(`{"fields":[{"key":"insecure","kind":"bool","default":false}]}`)
	if err := validateTCPSettings(new, defaultOff); err != nil {
		t.Fatalf("a default-off insecure setting was rejected: %v", err)
	}
}

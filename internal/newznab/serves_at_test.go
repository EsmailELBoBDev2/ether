package newznab

import "testing"

// A plugin can use another service on the indexer's machine, never the indexer.
func TestServesAt(t *testing.T) {
	for _, tc := range []struct {
		indexer, host, port string
		want                bool
	}{
		// The owner's machine: the port decides.
		{"http://192.168.1.5:9696", "192.168.1.5", "9696", true},
		{"http://192.168.1.5:9696", "::ffff:192.168.1.5", "9696", true},
		{"http://192.168.1.5:9696", "192.168.1.5", "", true},
		{"http://192.168.1.5:9696", "192.168.1.5", "7000", false},
		{"http://192.168.1.5:9696", "192.168.1.5", "80", false},
		{"http://192.168.1.5:9696", "192.168.1.6", "9696", false},
		{"http://prowlarr", "prowlarr", "80", true},
		{"http://prowlarr", "Prowlarr.", "443", true},
		{"http://prowlarr", "prowlarr", "7000", false},
		{"http://localhost:9696", "localhost", "7000", false},
		// A public indexer is refused as a whole.
		{"https://api.indexer.com", "api.indexer.com", "443", true},
		{"https://api.indexer.com", "api.indexer.com", "80", true},
		{"https://api.indexer.com", "API.indexer.com.", "8443", true},
		{"https://api.indexer.com", "other.indexer.com", "443", false},
		{"https://8.8.8.8", "8.8.8.8", "8080", true},
		// A public name with a port of its own is often the owner's machine.
		{"https://home.owner.com:9696", "home.owner.com", "9696", true},
		{"https://home.owner.com:9696", "home.owner.com", "443", true},
		{"https://home.owner.com:9696", "home.owner.com", "7000", false},
		{"", "", "80", false},
	} {
		if got := ServesAt(tc.indexer, tc.host, tc.port); got != tc.want {
			t.Errorf("ServesAt(%q, %q, %q) = %v", tc.indexer, tc.host, tc.port, got)
		}
	}
}

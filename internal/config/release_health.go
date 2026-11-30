package config

import (
	"net/url"
	"os"
	"strings"
)

const ReleaseBlocklistURLsEnv = "ETHER_RELEASE_BLOCKLIST_URLS"
const ReleaseHealthHubURLEnv = "ETHER_RELEASE_HEALTH_HUB_URL"
const MaxReleaseBlocklistURLs = 8

// ReleaseHealth configures optional sharing and subscriptions for Usenet releases.
type ReleaseHealth struct {
	BlocklistURLs []string `json:"blocklistUrls,omitempty"`
	HubURL        string   `json:"hubUrl,omitempty"`
	Lookup        bool     `json:"lookup,omitempty"`
	Report        bool     `json:"report,omitempty"`
	PlayEvents    bool     `json:"playEvents,omitempty"`
}

func EnvReleaseBlocklistURLs() (string, bool) { return os.LookupEnv(ReleaseBlocklistURLsEnv) }
func EnvReleaseHealthHubURL() (string, bool)  { return os.LookupEnv(ReleaseHealthHubURLEnv) }

func ReleaseHealthURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && len(raw) <= 4096 && u.Hostname() != "" &&
		(u.Scheme == "https" || u.Scheme == "http") && u.User == nil && u.Fragment == ""
}

func (c ReleaseHealth) Effective() ReleaseHealth {
	if raw, set := EnvReleaseBlocklistURLs(); set {
		c.BlocklistURLs = strings.FieldsFunc(raw, func(r rune) bool { return r == ',' || r == '\n' })
	}
	if raw, set := EnvReleaseHealthHubURL(); set {
		c.HubURL = strings.TrimSpace(raw)
	}
	return c
}

// UsenetReleaseHealth reads from the immutable configuration snapshot.
func (s *Store) UsenetReleaseHealth() (ReleaseHealth, []UsenetProvider) {
	u := s.Read().Usenet
	return u.ReleaseHealth.Effective(), u.Providers
}

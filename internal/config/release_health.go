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

// OperatorReleaseBlocklistURLs returns the deployment's read-only feeds.
func OperatorReleaseBlocklistURLs() []string {
	raw, _ := EnvReleaseBlocklistURLs()
	return mergeReleaseBlocklistURLs(strings.FieldsFunc(raw, func(r rune) bool { return r == ',' || r == '\n' }), nil)
}

func mergeReleaseBlocklistURLs(first, second []string) []string {
	var urls []string
	seen := make(map[string]bool)
	for _, group := range [][]string{first, second} {
		for _, raw := range group {
			if len(urls) == MaxReleaseBlocklistURLs {
				return urls
			}
			if u := strings.TrimSpace(raw); ReleaseHealthURL(u) && !seen[u] {
				urls = append(urls, u)
				seen[u] = true
			}
		}
	}
	return urls
}

func (c ReleaseHealth) Effective() ReleaseHealth {
	c.BlocklistURLs = mergeReleaseBlocklistURLs(OperatorReleaseBlocklistURLs(), c.BlocklistURLs)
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

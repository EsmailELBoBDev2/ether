package plex

import (
	"net/http"
	"strings"

	clientcaps "github.com/braedonsaunders/ether/internal/frontend/kit/caps"
)

type plexTokenRedirectClient struct {
	userAgentProduct string // exact product/version token
	product          string // X-Plex-Product on the measured part request, if any
	platform         string // X-Plex-Platform on the measured part request, if any
}

// Add only measured clients that send X-Plex-Token and drop it when following
// the 307 to a foreign origin. Record the exact version and wire identity.
var plexTokenRedirectClients = []plexTokenRedirectClient{}

func measuredPlexTokenRedirect(r *http.Request) bool {
	if len(plexTokenRedirectClients) == 0 || len(r.Header.Values("X-Plex-Token")) != 1 ||
		r.Header.Get("X-Plex-Token") == "" || clientcaps.RequestHeaderCredentialOtherThan(r, "X-Plex-Token") {
		return false
	}
	userAgents := r.Header.Values("User-Agent")
	if len(userAgents) != 1 {
		return false
	}
	products := strings.FieldsFunc(userAgents[0], func(r rune) bool {
		return r == ' ' || r == '\t' || r == '(' || r == ')'
	})
	for _, client := range plexTokenRedirectClients {
		if matchesMeasuredHeader(r.Header.Values("X-Plex-Product"), client.product) &&
			matchesMeasuredHeader(r.Header.Values("X-Plex-Platform"), client.platform) {
			for _, product := range products {
				if product == client.userAgentProduct {
					return true
				}
			}
		}
	}
	return false
}

func matchesMeasuredHeader(values []string, measured string) bool {
	if measured == "" {
		return len(values) == 0
	}
	return len(values) == 1 && values[0] == measured
}

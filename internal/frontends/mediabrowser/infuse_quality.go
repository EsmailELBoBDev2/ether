package mediabrowser

import (
	"strings"

	"github.com/braedonsaunders/ether/internal/frontend"
)

// Infuse advertises 200 Mbps for Original on its PlaybackInfo device profile.
const infuseOriginalBitrate = 200_000_000

func infuseVideoClient(protocol frontend.Protocol, product string) bool {
	product = strings.ToLower(strings.TrimSpace(product))
	return (protocol == "jellyfin" || protocol == "emby") &&
		strings.HasPrefix(product, "infuse") && product != "infuse-download"
}

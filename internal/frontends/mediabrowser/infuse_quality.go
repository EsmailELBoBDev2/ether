package mediabrowser

import (
	"net/url"
	"strconv"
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

func videoSizeQuery(query url.Values) (width, height int) {
	dimension := func(key string) int {
		n, err := strconv.ParseInt(singleHLSParam(query, key), 10, 32)
		if err != nil || n <= 0 {
			return 0
		}
		return int(n)
	}
	return dimension("MaxWidth"), dimension("MaxHeight")
}

func tighterVideoSize(current, requested int) int {
	if requested > 0 && (current <= 0 || requested < current) {
		return requested
	}
	return current
}

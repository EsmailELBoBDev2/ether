package caps

import (
	"strings"

	"github.com/braedonsaunders/ether/internal/core"
)

// NeedsSameOriginMedia covers browser playback on the MediaBrowser surfaces.
// Jellyfin Web (also used by Jellyfin Android's web player) and Emby's web
// player can make CORS media reads. Redirects cannot supply the CDN's CORS
// headers, including those needed to read Range responses. Native players
// such as Findroid, Swiftfin, Infuse and SenPlayer use the normal file path.
func NeedsSameOriginMedia(client core.ClientCaps, fetchMode string) bool {
	product := strings.ToLower(strings.TrimSpace(client.Product))
	return fetchMode == "cors" || product == "jellyfin web" || product == "emby web"
}

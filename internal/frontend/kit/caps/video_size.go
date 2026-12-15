package caps

import (
	"net/url"
	"strconv"

	"github.com/braedonsaunders/ether/internal/frontend/kit/route"
)

// VideoSizeLimits reads MediaBrowser's HLS dimensions as output ceilings.
func VideoSizeLimits(query url.Values) (width, height int) {
	dimension := func(key string) int {
		raw, present, valid := route.SingleQuery(query, key)
		if !present || !valid {
			return 0
		}
		n, err := strconv.ParseInt(raw, 10, 32)
		if err != nil || n < 2 {
			return 0
		}
		return int(n)
	}
	return TighterVideoSize(dimension("MaxWidth"), dimension("Width")),
		TighterVideoSize(dimension("MaxHeight"), dimension("Height"))
}

func TighterVideoSize(current, requested int) int {
	if requested > 0 && (current <= 0 || requested < current) {
		return requested
	}
	return current
}

package core

import "net/http"

// StartupRecoveryReason prefixes the decision when Ether applies startup limits.
const StartupRecoveryReason = "Used compatibility settings after a playback startup problem"

// PlaybackMediaDelivered reports whether a response has written playback
// media bytes. Callers that need a complete response check that separately.
func PlaybackMediaDelivered(method string, media bool, status int, written int64) bool {
	return method == http.MethodGet && media && written > 0 &&
		(status == http.StatusOK || status == http.StatusPartialContent)
}

// StartupMediaDelivered reports enough delivery to discount a startup failure
// inferred from a stop or retry. Small reads may only be container headers or
// an initialization segment.
func StartupMediaDelivered(bytes int64, redirectConfirmed bool) bool {
	return bytes >= 64<<10 || redirectConfirmed
}

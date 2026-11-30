package mediabrowser

import (
	"net/http/httptest"
	"strings"
	"testing"
)

// The sign-in page must replace a stored device id that RedeemWebCode would
// refuse (identity.Grants allows 16 to 128 characters). Jellyfin Web can
// store a 156-character _deviceId2, which made Watch fail with 401.
func TestWebSigninPageReplacesDeviceIDOutsideGrantLimits(t *testing.T) {
	rec := httptest.NewRecorder()
	webSigninPage(rec, httptest.NewRequest("GET", "/web/ether-signin", nil))
	body := rec.Body.String()
	if !strings.Contains(body, "if(!browser||browser.length<16||browser.length>128){") {
		t.Fatalf("sign-in page keeps a stored device id the grant rejects:\n%s", body)
	}
}

package mediabrowser

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"net/http"
	"os"
	"path"
	"strings"
	"time"
)

const jellyfinLoginFailure = `(function(){return e.UserId=null,e.AccessToken=null,Promise.resolve()})`

// A temporary outage is not an authentication rejection. Let the connection
// manager finish its callback-based connection flow with the saved token intact.
const etherLoginFailure = `(function(etherLoginError){if(etherLoginError&&401===etherLoginError.status)e.UserId=null,e.AccessToken=null;return Promise.resolve()})`

// Use the same ApiClient authentication header during reconnect as during
// sign-in and normal requests. The pinned web client's separate SDK header
// builder can send a different startup device claim on LG, triggering a 401
// and discarding a valid saved login. Reusing setRequestHeaders preserves both
// the credential and its device claim; server-side device checks stay intact.
const jellyfinReconnectDeviceHeaders = `headers:(n={},r=p.ud,i=(0,m.XL)({name:s.appName(),version:s.appVersion()},{id:s.deviceId(),name:s.deviceName()},e.AccessToken),(r=C(r))in n?Object.defineProperty(n,r,{value:i,enumerable:!0,configurable:!0,writable:!0}):n[r]=i,n)`
const etherReconnectDeviceHeaders = `headers:(function(){var etherHeaders={};s._getOrAddApiClient(e,t).setRequestHeaders(etherHeaders);return etherHeaders})()`
const jellyfinLoginRevision = "ether-login-retry-v3"

func compatibleWebAsset(name string, body []byte) ([]byte, bool) {
	switch path.Base(name) {
	case "main.jellyfin.bundle.js", "node_modules.jellyfin-apiclient.bundle.js":
		changed := false
		if bytes.Count(body, []byte(jellyfinLoginFailure)) == 1 {
			body = bytes.Replace(body, []byte(jellyfinLoginFailure), []byte(etherLoginFailure), 1)
			changed = true
		}
		if path.Base(name) == "main.jellyfin.bundle.js" && bytes.Count(body, []byte(jellyfinReconnectDeviceHeaders)) == 1 {
			body = bytes.Replace(body, []byte(jellyfinReconnectDeviceHeaders), []byte(etherReconnectDeviceHeaders), 1)
			changed = true
		}
		return body, changed
	case "index.html":
		result := string(body)
		for _, bundle := range []string{"main.jellyfin.bundle.js", "node_modules.jellyfin-apiclient.bundle.js"} {
			result = strings.ReplaceAll(result, bundle+"?", bundle+"?"+jellyfinLoginRevision+"=1&")
		}
		return []byte(result), result != string(body)
	}
	return body, false
}

func serveCompatibleWebAsset(w http.ResponseWriter, r *http.Request, full, name string) bool {
	switch path.Base(name) {
	case "index.html", "main.jellyfin.bundle.js", "node_modules.jellyfin-apiclient.bundle.js":
	default:
		return false
	}
	body, err := os.ReadFile(full)
	if err != nil {
		return false
	}
	patched, changed := compatibleWebAsset(name, body)
	if !changed {
		return false
	}
	sum := sha256.Sum256(patched)
	w.Header().Set("ETag", fmt.Sprintf(`"ether-%x"`, sum))
	w.Header().Set("X-Ether-Web-Compat", jellyfinLoginRevision)
	// The source artifact's timestamp does not describe transformed content.
	// ServeContent uses the content ETag, not its old Last-Modified value.
	http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(patched))
	return true
}

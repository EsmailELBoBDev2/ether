package debrid

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"

	"github.com/braedonsaunders/ether/internal/config"
)

// KeepFingerprint uses the account identity returned by the adapter.
// A provider without one gets a separate history after each key change.
func (a Account) KeepFingerprint(cfg config.DebridProvider) string {
	user := strings.TrimSpace(a.User)
	identity := "user\x00" + user
	if user == "" || user == "<nil>" {
		if cfg.APIKey == "" {
			return ""
		}
		identity = "key\x00" + cfg.APIKey
	}
	sum := sha256.Sum256([]byte(cfg.Kind + "\x00" + identity))
	return hex.EncodeToString(sum[:])
}

package sessions

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"strings"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/frontend"
)

const versionTokenPrefix = "v2_"
const versionTokenTagSize = 16

func compactVersionID(protocol frontend.Protocol) bool {
	return protocol == "jellyfin" || protocol == "emby"
}

func versionMAC(key []byte, protocol frontend.Protocol, payload []byte) []byte {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte("ether-version-handle-v2\x00" + string(protocol) + "\x00"))
	mac.Write(payload)
	return mac.Sum(nil)
}

// MediaBrowser clients use UUIDs for version item IDs, and Infuse sometimes
// returns only the first eight hex digits. Put the selector-dependent MAC
// first and encode the parent in the trailing seven bytes. RatingKeys fit
// within 56 bits. The 66-bit MAC is checked against a title-scoped selector
// before the encoded parent or selection can be used.
func versionID(key []byte, protocol frontend.Protocol, item core.RatingKey, release string) string {
	var parent [8]byte
	binary.BigEndian.PutUint64(parent[:], uint64(item))
	payload := append(parent[:], release...)
	tag := versionMAC(key, protocol, payload)
	if !compactVersionID(protocol) {
		sealed := append([]byte(nil), tag[:versionTokenTagSize]...)
		versionTokenCipher(key, sealed).XORKeyStream(payload, payload)
		return versionTokenPrefix + base64.RawURLEncoding.EncodeToString(append(sealed, payload...))
	}
	id := tag[:16]
	id[6] = id[6]&0x0f | 0x40
	id[8] = id[8]&0x3f | 0x80
	copy(id[9:], parent[1:])
	return versionUUID(id)
}

func versionUUID(id []byte) string {
	return fmt.Sprintf("%x-%x-%x-%x-%x", id[:4], id[4:6], id[6:8], id[8:10], id[10:])
}

func compactVersionParent(handle string) core.RatingKey {
	id, err := hex.DecodeString(strings.ReplaceAll(handle, "-", ""))
	if err != nil || len(id) != 16 {
		return 0
	}
	var parent [8]byte
	copy(parent[1:], id[9:])
	item := core.RatingKey(binary.BigEndian.Uint64(parent[:]))
	if !item.Valid() {
		return 0
	}
	return item
}

// Release selectors may contain private URLs. A synthetic IV derived from
// the authenticated plaintext keeps the token deterministic while keeping the
// selector opaque. Encryption and authentication use separate keys.
func versionTokenCipher(key, tag []byte) cipher.Stream {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte("ether-version-handle-v2-encryption"))
	block, _ := aes.NewCipher(mac.Sum(nil))
	return cipher.NewCTR(block, tag)
}

func normalizeVersionToken(handle string) string {
	if len(handle) > frontend.MaxVersionHandleLength {
		return ""
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(handle[len(versionTokenPrefix):])
	if err != nil || len(raw) < versionTokenTagSize+8+1 ||
		len(raw) > versionTokenTagSize+8+512 ||
		versionTokenPrefix+base64.RawURLEncoding.EncodeToString(raw) != handle {
		return ""
	}
	return handle
}

func decodeVersionToken(key []byte, protocol frontend.Protocol, handle string) (core.RatingKey, string) {
	if len(key) < 16 || compactVersionID(protocol) || !strings.HasPrefix(handle, versionTokenPrefix) || len(handle) > frontend.MaxVersionHandleLength {
		return 0, ""
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(handle[len(versionTokenPrefix):])
	if err != nil || len(raw) <= 8+versionTokenTagSize {
		return 0, ""
	}
	tag, payload := raw[:versionTokenTagSize], raw[versionTokenTagSize:]
	versionTokenCipher(key, tag).XORKeyStream(payload, payload)
	if !hmac.Equal(tag, versionMAC(key, protocol, payload)[:versionTokenTagSize]) {
		return 0, ""
	}
	return core.RatingKey(binary.BigEndian.Uint64(payload[:8])), string(payload[8:])
}

// legacyVersionID authenticates a reverse lookup from an older node.
func legacyVersionID(key []byte, protocol frontend.Protocol, item core.RatingKey, release string) string {
	mac := hmac.New(sha256.New, key)
	var k [8]byte
	binary.BigEndian.PutUint64(k[:], uint64(item))
	mac.Write([]byte("ether-version-id-v1\x00" + string(protocol) + "\x00"))
	mac.Write(k[:])
	mac.Write([]byte(release))
	id := mac.Sum(nil)[:16]
	id[6] = id[6]&0x0f | 0x40
	id[8] = id[8]&0x3f | 0x80
	return versionUUID(id)
}

package admin

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/braedonsaunders/ether/internal/atomicfile"
)

const setupCookie = "ether-setup"
const setupCodePath = "/api/setup/code"

type SetupCode struct {
	file    string
	digest  [sha256.Size]byte
	session string
	limit   *authLimiter
}

// NewSetupCode issues a startup code and an independent browser credential.
func NewSetupCode(dir string, log *slog.Logger, fresh bool) *SetupCode {
	file := filepath.Join(dir, "setup-code.txt")
	if !fresh {
		removeSetupCode(file, log)
		return nil
	}
	code := strings.TrimSpace(os.Getenv("ETHER_SETUP_TOKEN"))
	if code == "" {
		code = hex.EncodeToString(randomSetupBytes())
	}
	if err := atomicfile.Write(file, []byte(code+"\n"), 0o600); err != nil {
		log.Error("could not write setup code file", "err", err)
	} else {
		log.Info("First-run setup code written", "file", file)
	}
	return &SetupCode{file: file, digest: sha256.Sum256([]byte(code)),
		session: hex.EncodeToString(randomSetupBytes()), limit: newAuthLimiter()}
}

func randomSetupBytes() []byte {
	var b [16]byte
	rand.Read(b[:]) // Go's crypto/rand terminates the process if its source fails.
	return b[:]
}

func removeSetupCode(file string, log *slog.Logger) {
	if err := os.Remove(file); err != nil && !os.IsNotExist(err) {
		log.Warn("could not remove setup code file", "err", err)
	}
}

func (s *SetupCode) hasSession(r *http.Request) bool {
	if s == nil {
		return false
	}
	cookie, err := r.Cookie(setupCookie)
	return err == nil && subtle.ConstantTimeCompare([]byte(cookie.Value), []byte(s.session)) == 1
}

func (h *Handler) setupCodeAvailable(r *http.Request) bool {
	return h.deps.SetupCode != nil && h.deps.ProxyAuth == nil && !h.setupClosed(r) &&
		!h.deps.Config.Read().Plex.Claimed && (h.deps.OwnerConfigured == nil || !h.deps.OwnerConfigured(r.Context()))
}

// RemoteSetupAccess is the exception to the normal LAN policy on a fresh
// server. Redeeming the code admits requests to APIs that allow first-run
// setup. Routes that require an owner identity still require an owner token.
func (h *Handler) RemoteSetupAccess(r *http.Request) bool {
	if h.deps.SetupCode == nil || h.deps.Config.Read().SetupComplete {
		return false
	}
	p := strings.TrimPrefix(r.URL.Path, "/ether")
	if h.deps.SetupCode.hasSession(r) {
		return true
	}
	if p == setupCodePath && r.Method == http.MethodPost {
		return true // eligibility checked before redeeming a code
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		return false
	}
	return (p == "" || p == "/" || p == "/setup" || viewerConsolePath(p)) && h.setupCodeAvailable(r)
}

func (h *Handler) handleSetupCode(w http.ResponseWriter, r *http.Request) {
	if !csrfOK(r) || !h.setupCodeAvailable(r) {
		writeError(w, http.StatusForbidden, "setup_code_unavailable", "Setup code access is unavailable.")
		return
	}
	code := h.deps.SetupCode
	// Key on the socket peer so spoofed forwarding headers cannot evade the
	// limiter. Browsers sharing a reverse proxy share its attempt budget.
	if !code.limit.allow(r.RemoteAddr, time.Now()) {
		w.Header().Set("Retry-After", "60")
		writeError(w, http.StatusTooManyRequests, "setup_code_rate_limited", "Too many setup code attempts. Try again in a minute.")
		return
	}
	var body struct {
		Code string `json:"code"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	if decodeLoginJSON(w, r, &body) != nil {
		writeError(w, http.StatusBadRequest, "setup_code_invalid", "Enter a valid setup code.")
		return
	}
	digest := sha256.Sum256([]byte(strings.TrimSpace(body.Code)))
	if subtle.ConstantTimeCompare(digest[:], code.digest[:]) != 1 {
		writeError(w, http.StatusUnauthorized, "setup_code_invalid", "Enter a valid setup code.")
		return
	}
	origin, ok := requestOriginInfo(r, h.proxyPrefixes())
	http.SetCookie(w, &http.Cookie{Name: setupCookie, Value: code.session, Path: "/ether",
		HttpOnly: true, SameSite: http.SameSiteStrictMode, Secure: r.TLS != nil || (ok && origin.Scheme == "https")})
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

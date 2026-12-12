package app

import (
	"os"
	"path/filepath"

	"github.com/braedonsaunders/ether/internal/webclient"
)

// forkVelaWebEnv names a Vela web build baked into a fork image. When it
// points at a ready build, Ether serves that build (and its built-in skins)
// instead of the one the Apps page installs into the clients directory.
// Fork-only: upstream images leave it unset.
const forkVelaWebEnv = "ETHER_FORK_VELA_WEB_DIR"

// velaAssetsDir is the Vela web build this node serves.
func (a *App) velaAssetsDir() string {
	if dir := os.Getenv(forkVelaWebEnv); dir != "" && webclient.VelaReady(dir) {
		return dir
	}
	return filepath.Join(a.frontendClientsDir(), "vela")
}

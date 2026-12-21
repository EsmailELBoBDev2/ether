//go:build !windows

package store

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

// compactTempDir follows SQLite's Unix VFS directory search. A directory
// can pass the access check even when full, which the planner measures next.
func compactTempDir(configured string) (string, error) {
	for _, dir := range []string{configured, os.Getenv("SQLITE_TMPDIR"), os.Getenv("TMPDIR"), "/var/tmp", "/usr/tmp", "/tmp", "."} {
		if dir == "" {
			continue
		}
		if info, err := os.Stat(dir); err == nil && info.IsDir() && unix.Access(dir, unix.W_OK|unix.X_OK) == nil {
			return dir, nil
		}
	}
	return "", errors.New("store: no writable SQLite temporary directory")
}

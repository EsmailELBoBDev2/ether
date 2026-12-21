package store

import "os"

func compactTempDir(configured string) (string, error) {
	if configured != "" {
		return configured, nil
	}
	return os.TempDir(), nil
}

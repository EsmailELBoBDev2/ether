//go:build linux

package scan

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// rotationalClass reads /sys/block/*/queue/rotational via the device node
// holding path. 1 = spinning disk, 0 = SSD.
func rotationalClass(path string) DeviceClass {
	info, err := os.Stat(path)
	if err != nil {
		return ClassUnknown
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return ClassUnknown
	}
	major := uint64(st.Dev) >> 8
	minor := (uint64(st.Dev) & 0xff) | (uint64(st.Dev) >> 12 &^ 0xff)
	dev := filepath.Join("/sys/dev/block", fmt.Sprintf("%d:%d", major, minor))
	// The queue directory sits on the disk device, possibly a parent of
	// the partition node; walk up a few levels.
	dir := dev
	for range 4 {
		data, err := os.ReadFile(filepath.Join(dir, "queue", "rotational"))
		if err == nil {
			if strings.TrimSpace(string(data)) == "1" {
				return ClassRotational
			}
			return ClassSSD
		}
		dir = filepath.Dir(dir)
	}
	return ClassUnknown
}

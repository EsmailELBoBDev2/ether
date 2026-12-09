//go:build windows

package scan

import (
	"os"

	"golang.org/x/sys/windows"
)

// fileKeyOf uses volume serial + file index from
// GetFileInformationByHandle — the stable identity that survives renames
// on NTFS and ReFS.
func fileKeyOf(path string, _ os.FileInfo) FileKey {
	p, err := windows.UTF16PtrFromString(longPath(path))
	if err != nil {
		return FileKey{}
	}
	h, err := windows.CreateFile(p, windows.FILE_READ_ATTRIBUTES,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return FileKey{}
	}
	defer func() { _ = windows.CloseHandle(h) }()
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &info); err != nil {
		return FileKey{}
	}
	return FileKey{
		Volume: uint64(info.VolumeSerialNumber),
		Index:  uint64(info.FileIndexHigh)<<32 | uint64(info.FileIndexLow),
	}
}

// longPath adds the \\?\ prefix so paths past 260 chars open. UNC paths
// become \\?\UNC\server\share.
func longPath(path string) string {
	if len(path) < 248 {
		return path
	}
	switch {
	case len(path) >= 4 && path[:4] == `\\?\`:
		return path
	case len(path) >= 2 && path[:2] == `\\`:
		return `\\?\UNC\` + path[2:]
	default:
		return `\\?\` + path
	}
}

func deviceClassFor(string) DeviceClass { return ClassUnknown }

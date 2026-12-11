package transcode

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/braedonsaunders/ether/internal/core"
)

// sysfsDRM is where Linux lists DRM devices; tests point it elsewhere.
var sysfsDRM = "/sys/class/drm"

// GPUVendor names the vendor of a DRM render node ("/dev/dri/renderD128")
// from its PCI vendor id in sysfs: "intel", "amd", "nvidia", or "" when it
// is unknown or not on Linux. VA-API runs on Intel and AMD alike, so the
// backend name alone does not say whose hardware it is (#261).
func GPUVendor(device string) string {
	if device == "" {
		return ""
	}
	if resolved, err := filepath.EvalSymlinks(device); err == nil {
		device = resolved
	}
	b, err := os.ReadFile(filepath.Join(sysfsDRM, filepath.Base(device), "device", "vendor"))
	if err != nil {
		return ""
	}
	switch strings.ToLower(strings.TrimSpace(string(b))) {
	case "0x8086":
		return "intel"
	case "0x1002", "0x1022":
		return "amd"
	case "0x10de":
		return "nvidia"
	}
	return ""
}

// amdVAAPIUHDHEVC describes the source load on the Radeon VCN decoder.
// Use source dimensions even if the encoder only produces a small rendition.
func amdVAAPIUHDHEVC(hw core.HWAccel, v *core.StreamInfo) bool {
	return hw.Name == AccelVAAPI && v != nil && NormalizeCodec(v.Codec) == "hevc" &&
		(v.Width >= 3840 || v.Height >= 2160) &&
		(v.BitDepth > 8 || strings.EqualFold(v.Profile, "main 10") ||
			strings.EqualFold(v.PixelFormat, "yuv420p10le") || strings.EqualFold(v.PixelFormat, "p010le")) &&
		GPUVendor(vaapiDevice(hw)) == "amd"
}

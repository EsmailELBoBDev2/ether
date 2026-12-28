package transcode

import (
	"strings"
	"testing"

	"github.com/braedonsaunders/ether/internal/core"
)

func TestRadeonHDRUsesOneDownload(t *testing.T) {
	for _, tc := range []struct {
		name, vendor string
		vcn          int
		method       vaapiToneMethod
		simd         bool
		want         string
	}{
		{"copied Vulkan", "amd", 4, vaapiToneVulkan, true, "tonemapx="},
		{"copied Vulkan with scaling", "amd", 4, vaapiToneVulkanVPP, true, "tonemapx="},
		{"unsafe Main10", "amd", 3, vaapiToneVulkanVPP, true, "tonemapx="},
		{"without tonemapx", "amd", 4, vaapiToneVulkanVPP, false, "libplacebo="},
		{"OpenCL", "amd", 4, vaapiToneOpenCL, true, "tonemap_opencl="},
		{"VPP", "amd", 4, vaapiToneVPP, true, "tonemap_vaapi="},
		{"Intel", "intel", 4, vaapiToneVulkanVPP, true, "libplacebo="},
		{"Intel direct", "intel", 4, vaapiToneVulkanDirect, true, "hwmap=derive_device=vulkan"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			info := mustParse(t, "mkv_hevc_hdr10.json")
			s := baseSpec(info, core.Decision{Kind: core.DecisionTranscode, Container: ContainerFMP4, VideoCodec: "h264", ToneMap: true, MaxHeight: 1080, AudioCodec: "aac", AudioStream: 1, SubtitleStream: -1})
			s.Accel = core.HWAccel{Name: AccelVAAPI, Device: DefaultVAAPIDevice, Encoders: []string{"h264_vaapi"}}
			s.Features.drm = &drmGraphicsFacts{Vendor: tc.vendor, VCNMajor: tc.vcn}
			s.Features.filters["tonemapx"] = tc.simd
			s.Features.filters["scale_vaapi"] = true
			s.Features.vaapiToneMap = func(vaapiToneKey) vaapiToneMethod { return tc.method }
			m := &Manager{}
			m.guardDecode(&s, "")
			args := buildArgs(s)
			mustContain(t, args, tc.want, "-c:v h264_vaapi")
			if tc.want == "tonemapx=" {
				mustNotContain(t, args, "libplacebo", "vulkan")
				mustContain(t, args, "t=bt709:m=bt709:p=bt709")
				if tc.vcn == 3 {
					mustNotContain(t, args, "-hwaccel vaapi")
				} else {
					mustContain(t, args, "-hwaccel vaapi", "scale_vaapi=")
					graph := filterGraph(args)
					if strings.Index(graph, "scale_vaapi=") > strings.Index(graph, "tonemapx=") {
						t.Fatal(graph)
					}
				}
			}
		})
	}
}

package transcode

import (
	"testing"

	"github.com/braedonsaunders/ether/internal/core"
)

func TestVAAPIToneAdmission(t *testing.T) {
	for _, tc := range []struct {
		name                 string
		cpu, gpu             float64
		busy                 bool
		activeCPU, activeGPU int
		route                string
	}{
		{"cold", 0, 0, false, 0, 0, "cpu"},
		{"faster CPU", 5.8, 1.38, false, 0, 0, "cpu"},
		{"busy CPU with GPU headroom", 3, 1.6, true, 0, 0, "gpu"},
		{"busy CPU with marginal GPU", 3, 1.38, true, 0, 0, "cpu"},
		{"faster GPU", 1.3, 1.4, false, 0, 0, "gpu"},
		{"GPU contention prefers CPU with spare CPU throughput", 3, 1.79, false, 0, 1, "cpu"},
		{"second 4K conversion fits on GPU", 1.46, 1.81, false, 0, 1, "gpu"},
		{"third 4K conversion exhausts shared bandwidth", 1.46, 1.81, false, 0, 2, "unavailable"},
		{"third 720p conversion can offload", 4.07, 3.48, true, 2, 0, "gpu"},
		{"GPU contention exhausts headroom", 1.1, 1.5, true, 0, 1, "unavailable"},
		{"only GPU meets floor", 1.1, 1.3, false, 0, 0, "gpu"},
		{"neither meets floor", 1.1, 1.15, true, 0, 0, "unavailable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result := vaapiSpeedResult{cpu: tc.cpu, gpu: tc.gpu, method: vaapiToneVulkanVPP}
			got := result.choose(720, tc.busy, tc.activeCPU, tc.activeGPU)
			if got.Route != tc.route || (got.method != "") != (tc.route == "gpu") {
				t.Fatalf("got %+v, want %s", got, tc.route)
			}
		})
	}
}

func TestManagerDecideStepsDownSlowVAAPIToneMap(t *testing.T) {
	newMgr := func(entries map[vaapiSpeedKey]vaapiSpeedResult, vulkanUnavailable bool) *Manager {
		m := &Manager{
			hw: core.HWAccel{
				Name:     AccelVAAPI,
				Device:   "/dev/dri/renderD128",
				Encoders: []string{"h264_vaapi", "hevc_vaapi"},
			},
			feat: features{
				encoders: map[string]bool{"h264_vaapi": true, "hevc_vaapi": true},
				filters:  map[string]bool{"tonemapx": true, "scale_vaapi": true},
			},
		}
		if vulkanUnavailable {
			m.feat.vaapiVulkan = &vaapiVulkanState{}
			m.feat.vaapiVulkan.lost.Store(true)
		}
		m.vaapiSpeed = newVAAPISpeedCache(m)
		t.Cleanup(m.vaapiSpeed.close)
		for k, res := range entries {
			done := make(chan struct{})
			close(done)
			m.vaapiSpeed.runs[k] = &vaapiSpeedEntry{done: done, result: res}
		}
		return m
	}

	hdrInfo := func(w, h int) core.MediaInfo {
		return core.MediaInfo{
			Container: "mpegts",
			Streams: []core.StreamInfo{
				{
					Index: 0, Type: "video", Codec: "hevc", Width: w, Height: h,
					ColorTransfer: "smpte2084", ColorPrimaries: "bt2020", ColorSpace: "bt2020nc",
				},
				{Index: 1, Type: "audio", Codec: "pcm_bluray", Channels: 2},
			},
		}
	}
	sdrCaps := core.ClientCaps{
		Containers:    []string{"mp4"},
		HLSContainers: []string{"fmp4"},
		VideoCodecs:   []string{"h264"},
		AudioCodecs:   []string{"aac"},
	}
	opts := core.DecideOptions{DirectPlay: true, DirectStream: true, AudioStream: -1, SubtitleStream: -1}

	key2160 := vaapiSpeedKey{
		vaapiToneKey: vaapiToneKey{source: rangeHDR10, encoder: "h264_vaapi"},
		input:        2160,
		output:       2160,
	}
	key1080 := vaapiSpeedKey{
		vaapiToneKey: vaapiToneKey{source: rangeHDR10, encoder: "h264_vaapi"},
		input:        2160,
		output:       1080,
	}

	t.Run("cold cache leaves 4K decision untouched", func(t *testing.T) {
		m := newMgr(nil, false)
		d := m.Decide(hdrInfo(3840, 2160), sdrCaps, opts)
		if !d.ToneMap || d.MaxHeight != 2160 {
			t.Fatalf("got ToneMap=%v MaxHeight=%d, want true 2160", d.ToneMap, d.MaxHeight)
		}
	})

	t.Run("slow 4K steps down to 1080p", func(t *testing.T) {
		m := newMgr(map[vaapiSpeedKey]vaapiSpeedResult{
			key2160: {method: vaapiToneOpenCL, cpu: 0.69, gpu: 0.59},
			key1080: {method: vaapiToneOpenCL, cpu: 1.06, gpu: 1.34},
		}, false)
		d := m.Decide(hdrInfo(3840, 2160), sdrCaps, opts)
		if !d.ToneMap || d.MaxHeight != 1080 {
			t.Fatalf("got ToneMap=%v MaxHeight=%d, want true 1080", d.ToneMap, d.MaxHeight)
		}
	})

	t.Run("slow 4K scope movie fits 1920x1080 class", func(t *testing.T) {
		m := newMgr(map[vaapiSpeedKey]vaapiSpeedResult{
			key2160: {method: vaapiToneOpenCL, cpu: 0.69, gpu: 0.59},
			key1080: {method: vaapiToneOpenCL, cpu: 1.06, gpu: 1.34},
		}, false)
		info := hdrInfo(3840, 1600)
		d := m.Decide(info, sdrCaps, opts)
		w, h := displayOutputSize(info.Video(), d.MaxHeight)
		if !d.ToneMap || d.MaxHeight != 800 || vaapiResolutionClass(w, h) != 1080 {
			t.Fatalf("got ToneMap=%v MaxHeight=%d (%dx%d class=%d), want 800 (1920x800 class=1080)",
				d.ToneMap, d.MaxHeight, w, h, vaapiResolutionClass(w, h))
		}
	})

	t.Run("slow 4K and 1080p steps down to 720p", func(t *testing.T) {
		m := newMgr(map[vaapiSpeedKey]vaapiSpeedResult{
			key2160: {method: vaapiToneOpenCL, cpu: 0.69, gpu: 0.59},
			key1080: {method: vaapiToneOpenCL, cpu: 0.90, gpu: 0.95},
		}, false)
		d := m.Decide(hdrInfo(3840, 2160), sdrCaps, opts)
		if !d.ToneMap || d.MaxHeight != 720 {
			t.Fatalf("got ToneMap=%v MaxHeight=%d, want true 720", d.ToneMap, d.MaxHeight)
		}
	})

	t.Run("capable 4K host stays at 2160p", func(t *testing.T) {
		m := newMgr(map[vaapiSpeedKey]vaapiSpeedResult{
			key2160: {method: vaapiToneOpenCL, cpu: 1.46, gpu: 1.81},
		}, false)
		d := m.Decide(hdrInfo(3840, 2160), sdrCaps, opts)
		if !d.ToneMap || d.MaxHeight != 2160 {
			t.Fatalf("got ToneMap=%v MaxHeight=%d, want true 2160", d.ToneMap, d.MaxHeight)
		}
	})

	t.Run("HDR-capable client keeps 4K HDR without stepping down", func(t *testing.T) {
		m := newMgr(map[vaapiSpeedKey]vaapiSpeedResult{
			key2160: {method: vaapiToneOpenCL, cpu: 0.69, gpu: 0.59},
		}, false)
		hdrCaps := core.ClientCaps{
			Containers:    []string{"mp4"},
			HLSContainers: []string{"fmp4"},
			VideoCodecs:   []string{"h264", "hevc"},
			AudioCodecs:   []string{"aac"},
			HDR10:         true,
		}
		d := m.Decide(hdrInfo(3840, 2160), hdrCaps, opts)
		if d.ToneMap {
			t.Fatalf("HDR client unexpectedly tone-mapped: %+v", d)
		}
		if d.Kind == core.DecisionTranscode && d.MaxHeight != 2160 {
			t.Fatalf("HDR client stepped down to %d, want 2160", d.MaxHeight)
		}
	})

	t.Run("disabled Vulkan measurement does not cap CPU fallback", func(t *testing.T) {
		m := newMgr(map[vaapiSpeedKey]vaapiSpeedResult{
			key2160: {method: vaapiToneVulkanVPP, cpu: 0.69, gpu: 0.59},
		}, true)
		d := m.Decide(hdrInfo(3840, 2160), sdrCaps, opts)
		if !d.ToneMap || d.MaxHeight != 2160 {
			t.Fatalf("got ToneMap=%v MaxHeight=%d, want true 2160", d.ToneMap, d.MaxHeight)
		}
	})
}

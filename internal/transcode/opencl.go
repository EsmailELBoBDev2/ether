package transcode

import (
	"context"
	"sync"
	"sync/atomic"
)

const openCLDevice = "opencl=ocl"

// The FFmpeg inventory describes the build. Device creation also requires a
// working OpenCL runtime on this host. Keep the verdict in memory so restarting
// Ether can pick up a driver change.
type openCLProbe struct {
	check       func() bool
	once        sync.Once
	unavailable atomic.Bool
}

func newOpenCLProbe(d hwDetector) *openCLProbe {
	d.background = true
	return &openCLProbe{check: func() bool {
		return d.testRun(context.Background(), []string{
			"-hide_banner", "-nostdin", "-loglevel", "error",
			"-init_hw_device", openCLDevice,
			"-f", "lavfi", "-i", "nullsrc=s=16x16", "-frames:v", "1", "-f", "null", "-",
		}) == nil
	}}
}

func (f features) listsOpenCLToneMap() bool {
	return f.hwaccels["opencl"] && f.hasFilter("tonemap_opencl") && f.openCL != nil && !f.openCL.unavailable.Load()
}

func (f features) canOpenCLToneMap() bool {
	if !f.listsOpenCLToneMap() {
		return false
	}
	p := f.openCL
	p.once.Do(func() { p.unavailable.Store(!p.check()) })
	return !p.unavailable.Load()
}

package transcode

import (
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
)

func TestUnsupportedDecodeAdmission(t *testing.T) {
	now := time.Now()
	c := newDecodeProbeCache(nil, "", "", "", nil)
	t.Cleanup(c.close)
	c.now = func() time.Time { return now }
	va := core.HWAccel{Name: AccelVAAPI}
	nv := core.HWAccel{Name: AccelNVENC}
	mpeg4 := core.StreamInfo{Codec: "mpeg4", Profile: "Advanced Simple Profile", PixelFormat: "yuv420p"}
	h264 := core.StreamInfo{Codec: "h264", Profile: "High", PixelFormat: "yuv420p"}
	k := sourceDecodeKey(va, &mpeg4)
	c.results[k] = false
	c.reasons[k] = "stored: " + decodeFailurePrefix + "No support for codec mpeg4 profile 15"
	c.retries[k] = capabilityRetry{at: now.Add(time.Hour)}
	c.results[sourceDecodeKey(nv, &mpeg4)] = true
	c.results[sourceDecodeKey(va, &h264)] = true
	f := features{decode: c}
	for _, live := range []bool{true, false} {
		if f.decodeAllowed(va, &mpeg4, 0, live) {
			t.Fatal("accepted an input with a stored negative decode verdict")
		}
		if !f.decodeAllowed(nv, &mpeg4, 0, live) {
			t.Fatal("negative verdict leaked across devices")
		}
	}
	f.rememberUnsupportedDecode(nv, &mpeg4)
	for _, live := range []bool{true, false} {
		if f.decodeAllowed(nv, &mpeg4, 0, live) || !f.decodeAllowed(va, &h264, 0, live) {
			t.Fatal("runtime rejection must block only the failing device and source format")
		}
	}
	now = now.Add(slowLiveDecodeTTL)
	if !f.decodeAllowed(nv, &mpeg4, 0, true) {
		t.Fatal("expired runtime rejection still overrides the probe")
	}
}

func TestUnsupportedDecodeDoesNotHideDeviceFailure(t *testing.T) {
	const unsupported = "[mpeg4 @ 0x1] No support for codec mpeg4 profile 15"
	if !unsupportedHardwareDecode(unsupported) {
		t.Fatal("missed the VAAPI codec/profile rejection")
	}
	const deviceFailure = "[AVHWDeviceContext @ 0x2] device creation failed"
	for _, stderr := range []string{deviceFailure, unsupported + "\n" + deviceFailure,
		"Failed setup for format vaapi", "unsupported rate control"} {
		if unsupportedHardwareDecode(stderr) {
			t.Fatalf("misclassified %q as an unsupported decoder", stderr)
		}
	}
}

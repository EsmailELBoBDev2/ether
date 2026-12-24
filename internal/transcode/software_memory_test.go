package transcode

import "testing"

// Only a picture encoder reserves memory on a small server.
func TestSoundConversionNeedsNoEncoderMemory(t *testing.T) {
	for name, tc := range map[string]struct {
		args          []string
		video, charge bool
	}{
		"sound only":       {[]string{"-i", "x", "-c:v", "copy", "-c:a", "aac"}, false, true},
		"picture":          {[]string{"-i", "x", "-c:v", "libx264", "-c:a", "aac"}, true, true},
		"picture on a GPU": {[]string{"-i", "x", "-c:v", "h264_qsv", "-c:a", "aac"}, false, false},
		"copy":             {[]string{"-i", "x", "-c:v", "copy", "-c:a", "copy"}, false, false},
	} {
		c := Command{Args: tc.args}
		if got := softwareVideoEncode(c); got != tc.video {
			t.Errorf("%s reserves an encoder's memory: %v", name, got)
		}
		if got := softwareEncode(c); got != tc.charge {
			t.Errorf("%s is a conversion on the processor: %v", name, got)
		}
	}
}

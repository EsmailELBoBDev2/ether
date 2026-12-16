package transcode

import "strings"

// Inspect the actual output codecs after input selection. The selected device
// can differ from the encoder (for example, hardware decode with libx264).
// Raw frame pipes are stages of the same conversion, so the output encoder
// owns its reservation.
func softwareEncode(c Command) bool {
	if c.hardwareProbe || c.hardwareBackend != "" {
		return false
	}
	var audio, video, rawFrames bool
	input := false
	for i := 0; i+1 < len(c.Args); i++ {
		arg, value := c.Args[i], c.Args[i+1]
		if arg == "-i" {
			input = true
			i++
			continue
		}
		if !input {
			continue
		}
		switch {
		case arg == "-c:v" || strings.HasPrefix(arg, "-c:v:"):
			switch value {
			case "copy":
			case "rawvideo":
				rawFrames = true
			default:
				if hardwareVideoBackend(value) != "" {
					return false
				}
				video = true
			}
			i++
		case arg == "-c:a" || strings.HasPrefix(arg, "-c:a:"):
			audio = audio || value != "copy" && !strings.HasPrefix(value, "pcm_")
			i++
		}
	}
	return video || audio && !rawFrames
}

// hardwareVideoBackend returns the backend for a hardware encoder, when known.
func hardwareVideoBackend(codec string) string {
	for _, name := range [...]string{AccelVAAPI, AccelQSV, AccelAMF, AccelNVENC, AccelVideoToolbox} {
		if strings.HasSuffix(codec, "_"+name) {
			return name
		}
	}
	return ""
}

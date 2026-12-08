package core

// IsTextSubtitle reports whether a subtitle codec can be converted to
// WebVTT.
func IsTextSubtitle(codec string) bool {
	switch codec {
	case "subrip", "srt", "ass", "ssa", "webvtt", "mov_text", "text", "microdvd", "subviewer", "jacosub", "sami", "realtext", "stl", "ttml":
		return true
	}
	return false
}

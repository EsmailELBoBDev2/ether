package core

// ScreenSize holds the reported display dimensions. Only dimensions known
// to be in physical pixels can inform Auto quality.
type ScreenSize struct {
	Width    int  `json:"width"`
	Height   int  `json:"height"`
	Physical bool `json:"physical,omitempty"`
}

// ReleaseCeiling returns the smallest standard tier whose width or height
// fills the display after normalizing its orientation. It returns zero for
// unknown physical dimensions or a display larger than 1920×1080 on either axis.
func (s ScreenSize) ReleaseCeiling() int {
	long, short := max(s.Width, s.Height), min(s.Width, s.Height)
	if !s.Physical || short <= 0 || long > 1920 || short > 1080 {
		return 0
	}
	for _, tier := range [...]struct{ width, height int }{
		{426, 240},
		{640, 360},
		{854, 480},
		{1024, 576},
		{1280, 720},
		{1920, 1080},
	} {
		if tier.width >= long || tier.height >= short {
			return tier.height
		}
	}
	return 0
}

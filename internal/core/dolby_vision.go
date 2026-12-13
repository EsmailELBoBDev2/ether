package core

// DolbyVisionBaseRange classifies the base picture using the reported
// compatibility ID before falling back to transfer metadata on older probes.
// An empty result means the base is absent or its range is unknown.
func DolbyVisionBaseRange(v *StreamInfo) string {
	if v == nil || v.DolbyVisionBLPresent != nil && !*v.DolbyVisionBLPresent {
		return ""
	}
	profile := v.DolbyVisionProfile
	if v.ProbedDolbyVisionProfile != nil && *v.ProbedDolbyVisionProfile > 0 {
		profile = *v.ProbedDolbyVisionProfile
	}
	switch profile {
	case 5:
		return ""
	case 7:
		if v.DolbyVisionCompatibilityID == 6 {
			return "hdr10"
		}
	case 8, 10:
		switch v.DolbyVisionCompatibilityID {
		case 1:
			return "hdr10"
		case 2:
			return "sdr"
		case 4:
			return "hlg"
		case 6:
			// Some Blu-ray remuxes retain ID 6; use their transfer signal.
			if profile != 8 {
				return ""
			}
		case 0:
			if v.DolbyVisionConfigurationPresent != nil && *v.DolbyVisionConfigurationPresent {
				return ""
			}
		default:
			return ""
		}
	}
	switch v.ColorTransfer {
	case "smpte2084":
		return "hdr10"
	case "arib-std-b67":
		return "hlg"
	case "bt709", "bt470bg", "smpte170m", "bt2020-10", "bt2020-12", "iec61966-2-1", "gamma22", "gamma28":
		return "sdr"
	}
	return ""
}

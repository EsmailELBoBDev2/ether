package core

import "fmt"

// ValidClientThroughput checks a measured client download rate in bits/s.
func ValidClientThroughput(bps float64) bool {
	return bps > 0 && bps <= 10_000_000_000
}

// ClientDeliveryEstimator keeps last-mile measurements separate from provider
// reads. Its budget is advisory and zero until there is fresh corroboration.
type ClientDeliveryEstimator interface {
	ObserveClientThroughput(viewerID int64, caps ClientCaps, bps float64)
	ClientDeliveryBudgetKbps(viewerID int64, caps ClientCaps) int
}

type AutoSelectionReason string

const (
	AutoConnectionEstimate AutoSelectionReason = "connection_estimate"
	AutoSourceDelivery     AutoSelectionReason = "source_delivery"
	AutoResumeSource       AutoSelectionReason = "resume_source"
	AutoSourceSelection    AutoSelectionReason = "source_selection"
)

// UploadBudgetReason identifies the configured per-stream allowance.
func UploadBudgetReason(kbps int) string {
	return fmt.Sprintf("upload budget %.1f Mbps (configured)", float64(kbps)/1000)
}

func (c ClientCaps) BitrateLimitReason(sourceKbps, limitKbps int) string {
	switch {
	case c.UploadBudgetCapKbps == limitKbps:
		return fmt.Sprintf("bitrate %d kbps exceeds %s", sourceKbps, UploadBudgetReason(limitKbps))
	case c.QualityRuleMaxBitrateKbps == limitKbps:
		return fmt.Sprintf("bitrate %d kbps exceeds %d kbps quality rule limit", sourceKbps, limitKbps)
	case c.Remote:
		return fmt.Sprintf("bitrate %d kbps exceeds %d kbps client limit", sourceKbps, limitKbps)
	default:
		return fmt.Sprintf("bitrate %d kbps exceeds %d kbps limit", sourceKbps, limitKbps)
	}
}

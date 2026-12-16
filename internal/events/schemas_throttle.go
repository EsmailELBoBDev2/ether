package events

import "time"

const (
	EventSourceThrottleRecovered    = "source.throttle.recovered"
	EventSourceThrottlePlayAffected = "source.throttle.play_affected"
)

// SourceThrottlePayload identifies the account whose cooldown cleared or affected a Play.
type SourceThrottlePayload struct {
	SourceID   string     `json:"sourceId"`
	SourceName string     `json:"sourceName"`
	SourceKind string     `json:"sourceKind"`
	RetryAt    *time.Time `json:"retryAt,omitempty"`
	TitleName  string     `json:"titleName,omitempty"`
	ViewerName string     `json:"viewerName,omitempty"`
	DeviceName string     `json:"deviceName,omitempty"`
}

func init() {
	registerBuiltin(func(r *Registry) {
		registerMediaSchema[SourceThrottlePayload](r, EventSchema{
			Type: EventSourceThrottleRecovered, Version: 1, Domain: "source", Owner: OwnerBuiltin,
			Label:       "Account answered after a pause",
			Description: "The account answered successfully after its cooldown.",
		})
		registerMediaSchema[SourceThrottlePayload](r, EventSchema{
			Type: EventSourceThrottlePlayAffected, Version: 1, Domain: "source", Owner: OwnerBuiltin,
			Label:       "A play was affected by an account pause",
			Description: "An account pause delayed or interrupted a play request.",
		})
	})
}

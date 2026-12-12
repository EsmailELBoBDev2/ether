package core

// ReportablePlay is a recent play with a known release.
type ReportablePlay struct {
	ID          string         `json:"playId"`
	Title       string         `json:"title"`
	Started     int64          `json:"started"`
	ReleaseName string         `json:"releaseName,omitempty"`
	Reported    bool           `json:"reported"`
	Key         core.RatingKey `json:"-"`
	ReleaseID   string         `json:"-"`
}

package frontend

type LiveReminderPreferences struct {
	LeadMinutes int    `json:"leadMinutes"`
	Mode        string `json:"mode"`
}

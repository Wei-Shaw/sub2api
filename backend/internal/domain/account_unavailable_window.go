package domain

// AccountUnavailableWindow repeats every week in Beijing time. Days are ISO
// weekdays (Monday=1). End is exclusive, and an earlier end crosses midnight.
// 00:00 to 00:00 closes the selected day for 24 hours.
type AccountUnavailableWindow struct {
	Days  []int  `json:"days"`
	Start string `json:"start"`
	End   string `json:"end"`
}

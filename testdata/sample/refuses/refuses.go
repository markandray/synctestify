package refuses

import "time"

// Year has a branch that only runs at a real-world date.
func Year(now time.Time) string {
	if now.Year() > 2020 {
		return "recent"
	}
	return "old"
}

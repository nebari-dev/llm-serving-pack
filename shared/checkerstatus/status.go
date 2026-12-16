// Package checkerstatus is the limit checker's status: what one checker pod
// serves at GET /status on its health port, and what the key manager reads
// from every pod to show an admin whether the checkers are working.
package checkerstatus

import "time"

// Path is where a checker serves its Status, on its health port.
const Path = "/status"

// Status is one checker pod's counts since it started. They reset when the
// pod restarts, so StartedAt says since when.
type Status struct {
	// Pod is the pod's name (its hostname).
	Pod       string    `json:"pod"`
	StartedAt time.Time `json:"startedAt"`
	// Checks is every call decided, refused or not, failed open or not.
	Checks   int64 `json:"checks"`
	Refusals int64 `json:"refusals"`
	// FailOpen counts the calls let through unchecked, by reason (the
	// reasons of llm.limit.fail_open). A reason with none is left out.
	FailOpen map[string]int64 `json:"failOpen"`
	// SpendAgeSeconds is the time since the last successful spend refresh;
	// null before the first one.
	SpendAgeSeconds *float64 `json:"spendAgeSeconds"`
}

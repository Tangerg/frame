package sqlite

import framehost "github.com/Tangerg/frame/runtime/host"

// submissionState is this store's own stored spelling. settlement projects it
// onto the Host's CommitState; neither vocabulary is derived from the other.
type submissionState string

const (
	submissionPrepared     submissionState = "prepared"
	submissionCommitted    submissionState = "committed"
	submissionNotCommitted submissionState = "not_committed"
)

// Prepared is durable intent, not a terminal business conclusion.
func (s submissionState) settlement() framehost.CommitState {
	switch s {
	case submissionCommitted:
		return framehost.Committed
	case submissionNotCommitted:
		return framehost.NotCommitted
	default:
		return framehost.CommitIndeterminate
	}
}

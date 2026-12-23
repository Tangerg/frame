package sqlite

import framehost "github.com/Tangerg/frame/runtime/host"

type submissionState string

const (
	submissionPrepared     submissionState = "prepared"
	submissionCommitted    submissionState = "committed"
	submissionNotCommitted submissionState = "not_committed"
)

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

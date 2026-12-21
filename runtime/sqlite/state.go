package sqlite

import (
	"errors"

	framehost "github.com/Tangerg/frame/runtime/host"
)

// submissionState is this store's own stored spelling. settlement projects it
// onto the Host's CommitState; neither vocabulary is derived from the other.
type submissionState string

const (
	submissionPrepared     submissionState = "prepared"
	submissionCommitted    submissionState = "committed"
	submissionNotCommitted submissionState = "not_committed"
)

// Prepared is durable intent, not a terminal business conclusion. Unknown
// stored states are corruption rather than another spelling of that intent.
func (s submissionState) settlement() (framehost.CommitState, error) {
	switch s {
	case submissionPrepared:
		return framehost.CommitIndeterminate, nil
	case submissionCommitted:
		return framehost.Committed, nil
	case submissionNotCommitted:
		return framehost.NotCommitted, nil
	default:
		return framehost.CommitIndeterminate, errors.Join(ErrIndeterminate, errors.New("sqlite: invalid stored submission state"))
	}
}

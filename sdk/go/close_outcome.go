package frame

import "errors"

type CloseFailure struct {
	Resource string `json:"resource"`
	Detail   string `json:"detail"`
}

// CloseOutcome is bounded close evidence. Pending names the resources that
// still await release proof. ActiveWork counts intervals that have not
// finished.
type CloseOutcome struct {
	ID              uint64         `json:"id"`
	Released        bool           `json:"released"`
	Pending         []string       `json:"pending"`
	ActiveWork      int            `json:"activeWork"`
	Failures        []CloseFailure `json:"failures"`
	OmittedFailures uint64         `json:"omittedFailures"`
}

type ReleaseProof struct {
	CloseID uint64 `json:"closeId"`
}

type closeStatus uint8

type closeConclusion struct{ status closeStatus }

const (
	closeUnconfirmed closeStatus = 1 << iota
	closeFailed
)

func (s closeStatus) err() error {
	if s == 0 {
		return nil
	}
	return closeConclusion{status: s}
}

func (c closeConclusion) Error() string { return errors.Join(c.Unwrap()...).Error() }

func (c closeConclusion) Unwrap() []error {
	var status []error
	if c.status&closeUnconfirmed != 0 {
		status = append(status, ErrUnconfirmedRelease)
	}
	if c.status&closeFailed != 0 {
		status = append(status, ErrCloseFailed)
	}
	return status
}

func (o CloseOutcome) status() closeStatus {
	var status closeStatus
	if !o.Released {
		status |= closeUnconfirmed
	}
	if len(o.Failures) > 0 || o.OmittedFailures > 0 {
		status |= closeFailed
	}
	return status
}

func (o CloseOutcome) Err() error { return o.status().err() }

func (o CloseOutcome) ResourceState(err error) (ReleaseState, error) {
	if o.Released {
		return ResourceReleased, err
	}
	switch original := err.(type) {
	case closeConclusion:
		err = (original.status &^ closeUnconfirmed).err()
	case *localCloseError:
		err = newLocalCloseError(original.status&^closeUnconfirmed, original.additional, original.causes)
	}
	return ResourceUnconfirmed, err
}

var (
	ErrProcessUnavailable = errors.New("frame: the process is not available")
	ErrUnconfirmedRelease = errors.New("frame: the release of a resource is not confirmed")
	ErrCloseFailed        = errors.New("frame: resource cleanup failed")
)

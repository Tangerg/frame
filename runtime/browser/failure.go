package browser

import (
	"context"
	"errors"
	"net/http"
	"slices"

	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/runtime/sqlite"
	"github.com/Tangerg/frame/sdk/go"
)

// controlProblem is how one kind of failure reaches a Runtime. A refusal is the
// final answer to its request. After anything else the Runtime may repeat the
// request under the same identity.
type controlProblem struct {
	code    string
	message string
	status  int
	refuses bool
	causes  []error
}

var (
	uncertainProblem = controlProblem{
		code: "outcome_unknown", message: "repeat the request under the same identity to learn its outcome", status: http.StatusServiceUnavailable,
		causes: []error{sqlite.ErrIndeterminate},
	}
	deniedProblem = controlProblem{
		code: "permission_denied", message: "the original Realm is not authorized for this operation", status: http.StatusForbidden, refuses: true,
		causes: []error{framehost.ErrFenced},
	}
	invalidProblem = controlProblem{
		code: "invalid_plan", message: "the control request does not match its original identity", status: http.StatusBadRequest, refuses: true,
		causes: []error{frame.ErrInvalid, frame.ErrConflict},
	}
	capacityProblem = controlProblem{
		code: "capacity", message: "the configured capacity is exhausted", status: http.StatusTooManyRequests, refuses: true,
		causes: []error{frame.ErrCapacity},
	}
	mismatchProblem = controlProblem{
		code: "contract_mismatch", message: "the exact contract does not match", status: http.StatusConflict, refuses: true,
		causes: []error{frame.ErrContractMismatch},
	}
)

// A failure reports the first problem that caused it, so an unknown outcome
// dominates a refusal joined to it.
var controlProblems = []controlProblem{
	uncertainProblem,
	deniedProblem,
	invalidProblem,
	capacityProblem,
	mismatchProblem,
	{
		code: "stale_binding", message: "the original binding is no longer current", status: http.StatusConflict, refuses: true,
		causes: []error{framehost.ErrStaleBinding},
	},
	{
		code: "closed", message: "the original owner is closed", status: http.StatusConflict, refuses: true,
		causes: []error{frame.ErrClosed},
	},
	{
		code: "close_unconfirmed", message: "the original exit has not yet been confirmed", status: http.StatusConflict,
		causes: []error{frame.ErrUnconfirmedRelease},
	},
	{
		code: "unavailable", message: "the original control operation is unavailable", status: http.StatusServiceUnavailable,
		causes: []error{
			framehost.ErrUnavailable, framehost.ErrInUse, framehost.ErrAmbiguous, framehost.ErrDependencyCycle,
			framehost.ErrRecoveryRequired, framehost.ErrResyncRequired, context.Canceled, context.DeadlineExceeded,
		},
	},
}

// mismatch refuses a message that breaks the control contract. Its text names
// the broken rule and nothing of the application, so a Runtime may read it.
type mismatch string

func (m mismatch) Error() string { return string(m) }

func (m mismatch) Is(target error) bool { return target == frame.ErrContractMismatch }

func problemOf(err error) controlProblem {
	if broken, ok := errors.AsType[mismatch](err); ok {
		problem := mismatchProblem
		problem.message = broken.Error()
		return problem
	}
	for _, problem := range controlProblems {
		if slices.ContainsFunc(problem.causes, func(cause error) bool { return errors.Is(err, cause) }) {
			return problem
		}
	}
	return uncertainProblem
}

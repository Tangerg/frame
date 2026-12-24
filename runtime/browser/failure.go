package browser

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"

	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/runtime/sqlite"
	"github.com/Tangerg/frame/sdk/go"
)

type controlProblem struct {
	code    string
	message string
	status  int
	refuses bool
	level   slog.Level
	causes  []error
}

var (
	uncertainProblem = controlProblem{
		code: "outcome_unknown", message: "the request may have taken effect; repeat it to learn its result, and see the log of the Host for the cause",
		status: http.StatusServiceUnavailable, level: slog.LevelError,
		causes: []error{sqlite.ErrIndeterminate},
	}
	deniedProblem = controlProblem{
		code: "permission_denied", message: "what allowed the request has ended",
		status: http.StatusForbidden, refuses: true, level: slog.LevelDebug,
		causes: []error{framehost.ErrFenced},
	}
	invalidProblem = controlProblem{
		code: "invalid_plan", message: "the request is not valid; the log of the Host has the cause",
		status: http.StatusBadRequest, refuses: true, level: slog.LevelWarn,
		causes: []error{frame.ErrInvalid, frame.ErrConflict},
	}
	capacityProblem = controlProblem{
		code: "capacity", message: "a limit of the Host is reached; its log has the cause",
		status: http.StatusTooManyRequests, refuses: true, level: slog.LevelWarn,
		causes: []error{frame.ErrCapacity},
	}
	mismatchProblem = controlProblem{
		code: "contract_mismatch", message: "the request does not match a contract; the log of the Host has the cause",
		status: http.StatusConflict, refuses: true, level: slog.LevelWarn,
		causes: []error{frame.ErrContractMismatch},
	}
)

var controlProblems = []controlProblem{
	uncertainProblem,
	deniedProblem,
	invalidProblem,
	capacityProblem,
	mismatchProblem,
	{
		code: "stale_binding", message: "something that the request refers to has changed or ended",
		status: http.StatusConflict, refuses: true, level: slog.LevelDebug,
		causes: []error{framehost.ErrStaleBinding},
	},
	{
		code: "closed", message: "something that the request needs is closed",
		status: http.StatusConflict, refuses: true, level: slog.LevelDebug,
		causes: []error{frame.ErrClosed},
	},
	{
		code: "close_unconfirmed", message: "the exit is not confirmed yet",
		status: http.StatusConflict, level: slog.LevelDebug,
		causes: []error{frame.ErrUnconfirmedRelease},
	},
	{
		code: "unavailable", message: "the Host cannot serve the request now; its log has the cause",
		status: http.StatusServiceUnavailable, level: slog.LevelWarn,
		causes: []error{
			framehost.ErrUnavailable, framehost.ErrInUse, framehost.ErrAmbiguous, framehost.ErrDependencyCycle,
			framehost.ErrRecoveryRequired, framehost.ErrResyncRequired, context.Canceled, context.DeadlineExceeded,
		},
	},
}

func problemOf(err error) controlProblem {
	for _, problem := range controlProblems {
		if slices.ContainsFunc(problem.causes, func(cause error) bool { return errors.Is(err, cause) }) {
			return problem
		}
	}
	return uncertainProblem
}

// told is a failure that a page may read. Every other failure can contain what
// only the Host may know, so the page gets its category and the Host logs it.
type told struct {
	category error
	message  string
}

func tell(category error, format string, arguments ...any) error {
	return told{category, fmt.Sprintf(format, arguments...)}
}

func (t told) Error() string { return t.category.Error() + ": " + t.message }

func (t told) Unwrap() error { return t.category }

func answer(err error) (problem controlProblem, explained bool) {
	problem = problemOf(err)
	if cause, ok := errors.AsType[told](err); ok && problemOf(cause).code == problem.code {
		problem.message = cause.message
		return problem, true
	}
	return problem, false
}

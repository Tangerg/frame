package browser

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"

	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/runtime/sqlite"
	"github.com/Tangerg/frame/sdk/go"
	"github.com/samber/lo"
)

const (
	invalidFailure          = "invalid"
	closedFailure           = "closed"
	staleBindingFailure     = "stale_binding"
	unavailableFailure      = "unavailable"
	inUseFailure            = "in_use"
	ambiguousFailure        = "ambiguous"
	dependencyCycleFailure  = "dependency_cycle"
	contractMismatchFailure = "contract_mismatch"
	recoveryRequiredFailure = "recovery_required"
	fencedFailure           = "fenced"
	capacityFailure         = "capacity"
	resyncRequiredFailure   = "resync_required"
	closeUnconfirmedFailure = "close_unconfirmed"
	conflictFailure         = "conflict"
	cancelledFailure        = "cancelled"
	deadlineFailure         = "deadline"
	unknownReceiptFailure   = "outcome_unknown"
)

type httpProblemKind struct {
	code, message string
	status        int
	refuses       bool
}

var (
	deniedProblem      = httpProblemKind{code: "permission_denied", message: "the original Realm is not authorized for this operation", status: http.StatusForbidden, refuses: true}
	invalidProblem     = httpProblemKind{code: "invalid_plan", message: "the control request does not match its original identity", status: http.StatusBadRequest, refuses: true}
	capacityProblem    = httpProblemKind{code: capacityFailure, message: "the configured capacity is exhausted", status: http.StatusTooManyRequests, refuses: true}
	uncertainProblem   = httpProblemKind{code: unknownReceiptFailure, message: "observe the original operation to resolve its outcome", status: http.StatusServiceUnavailable}
	unavailableProblem = httpProblemKind{code: unavailableFailure, message: "the original control operation is unavailable", status: http.StatusServiceUnavailable}
)

type failureCategory struct {
	code    string
	err     error
	problem httpProblemKind
}

// Receipts preserve every category; HTTP uses the first matching projection.
// Unknown outcome must dominate a secondary refusal after dispatch.
var receiptFailures = []failureCategory{
	{unknownReceiptFailure, sqlite.ErrIndeterminate, uncertainProblem},
	{fencedFailure, framehost.ErrFenced, deniedProblem},
	{invalidFailure, frame.ErrInvalid, invalidProblem},
	{conflictFailure, sqlite.ErrConflict, invalidProblem},
	{capacityFailure, frame.ErrCapacity, capacityProblem},
	{contractMismatchFailure, frame.ErrContractMismatch, httpProblemKind{code: contractMismatchFailure, message: "the exact contract does not match", status: http.StatusConflict, refuses: true}},
	{staleBindingFailure, framehost.ErrStaleBinding, httpProblemKind{code: staleBindingFailure, message: "the original binding is no longer current", status: http.StatusConflict, refuses: true}},
	{closedFailure, frame.ErrClosed, httpProblemKind{code: closedFailure, message: "the original owner is closed", status: http.StatusConflict, refuses: true}},
	{closeUnconfirmedFailure, frame.ErrUnconfirmedRelease, httpProblemKind{code: closeUnconfirmedFailure, message: "the original exit has not yet been confirmed", status: http.StatusConflict}},
	{unavailableFailure, framehost.ErrUnavailable, unavailableProblem},
	{inUseFailure, framehost.ErrInUse, unavailableProblem},
	{ambiguousFailure, framehost.ErrAmbiguous, unavailableProblem},
	{dependencyCycleFailure, framehost.ErrDependencyCycle, unavailableProblem},
	{recoveryRequiredFailure, framehost.ErrRecoveryRequired, unavailableProblem},
	{resyncRequiredFailure, framehost.ErrResyncRequired, unavailableProblem},
	{cancelledFailure, context.Canceled, unavailableProblem},
	{deadlineFailure, context.DeadlineExceeded, unavailableProblem},
}

var controlProblems = lo.UniqBy(
	lo.Map(receiptFailures, func(category failureCategory, _ int) httpProblemKind { return category.problem }),
	func(problem httpProblemKind) string { return problem.code },
)

// Only admission writes these categories. The original cause remains available
// for explicit inspection but cannot change receipt or HTTP classification.
type controlFailure struct {
	codes []string
	cause error
}

func (f *controlFailure) Error() string {
	return "browser: control operation failed: " + strings.Join(f.codes, ", ")
}

func (f *controlFailure) Unwrap() error { return f.cause }

func (f *controlFailure) Is(target error) bool {
	index := slices.IndexFunc(receiptFailures, func(category failureCategory) bool { return category.err == target })
	return index >= 0 && slices.Contains(f.codes, receiptFailures[index].code)
}

func unknownControlFailure() *controlFailure {
	return &controlFailure{codes: []string{unknownReceiptFailure}, cause: sqlite.ErrIndeterminate}
}

// captureControlFailure fixes the receipt categories once; a failure without a
// known category has an unknown outcome.
func captureControlFailure(err error) error {
	if err == nil {
		return nil
	}
	if captured, ok := err.(*controlFailure); ok {
		return captured
	}
	codes := lo.FilterMap(receiptFailures, func(category failureCategory, _ int) (string, bool) {
		return category.code, errors.Is(err, category.err)
	})
	if len(codes) == 0 {
		codes = []string{unknownReceiptFailure}
	}
	return &controlFailure{codes: codes, cause: err}
}

func captureReceiptFailures(err error) []string {
	if err == nil {
		return nil
	}
	return slices.Clone(captureControlFailure(err).(*controlFailure).codes)
}

func restoreControlFailure(codes []string) (*controlFailure, error) {
	if len(codes) == 0 || len(codes) > len(receiptFailures) {
		return nil, sqlite.ErrConflict
	}
	matched := make([]bool, len(receiptFailures))
	var causes []error
	for _, code := range codes {
		index := slices.IndexFunc(receiptFailures, func(category failureCategory) bool { return category.code == code })
		if index < 0 || matched[index] {
			return nil, sqlite.ErrConflict
		}
		matched[index] = true
		causes = append(causes, receiptFailures[index].err)
	}
	// Restored codes take the canonical category order, whatever order was stored.
	ordered := lo.FilterMap(receiptFailures, func(category failureCategory, index int) (string, bool) { return category.code, matched[index] })
	return &controlFailure{codes: ordered, cause: errors.Join(causes...)}, nil
}

func classifyProblem(err error) httpProblemKind {
	codes := captureReceiptFailures(err)
	for _, category := range receiptFailures {
		if slices.Contains(codes, category.code) {
			return category.problem
		}
	}
	return unavailableProblem
}

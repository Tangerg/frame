package frame

import (
	"errors"
	"fmt"
	"slices"
	"sync"
	"weak"

	"github.com/samber/lo"
)

// CloseCauses is a local, caller-owned observation of original resource errors.
// Keeping it alive opts into retaining those errors and anything they reference.
// Lifetime stores only a weak reference and bounded diagnostic projections.
type CloseCauses struct {
	mu     sync.Mutex
	causes []*closeCause
	report *closeCauseReport
}

type closeCause struct {
	resource string
	cause    error
}

func (e *closeCause) Error() string { return fmt.Sprintf("frame: close %s: %v", e.resource, e.cause) }
func (e *closeCause) Unwrap() error { return e.cause }

type closeCauseReport struct {
	causes []*closeCause
}

func (e *closeCauseReport) merge(other *closeCauseReport) *closeCauseReport {
	if e == nil {
		return other
	}
	if other == nil || other == e {
		return e
	}
	causes := lo.Union(e.causes, other.causes)
	if len(causes) == len(e.causes) {
		return e
	}
	return &closeCauseReport{causes: causes}
}

func (e *closeCauseReport) Error() string { return errors.Join(e.Unwrap()...).Error() }
func (e *closeCauseReport) Unwrap() []error {
	return lo.Map(e.causes, func(cause *closeCause, _ int) error { return cause })
}

type localCloseError struct {
	status     closeStatus
	additional []error
	causes     *closeCauseReport
}

func newLocalCloseError(status closeStatus, additional []error, causes *closeCauseReport) error {
	if causes == nil && len(additional) == 0 {
		return status.err()
	}
	if causes == nil && status == 0 && len(additional) == 1 {
		return additional[0]
	}
	return &localCloseError{status: status, additional: additional, causes: causes}
}

func (e *localCloseError) Error() string { return errors.Join(e.Unwrap()...).Error() }
func (e *localCloseError) Unwrap() []error {
	var causes []error
	if status := e.status.err(); status != nil {
		causes = append(causes, status)
	}
	if e.causes != nil {
		causes = append(causes, e.causes)
	}
	return append(causes, e.additional...)
}

// ObserveCloseCauses must precede the failures of interest. It shares the live
// observation, without reconstructing past causes from diagnostic strings.
func (l *lifetimeRecord) ObserveCloseCauses() *CloseCauses {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closing.releasedLocked() {
		return &CloseCauses{}
	}
	if current := l.causes.Value(); current != nil {
		return current
	}
	observation := &CloseCauses{}
	l.causes = weak.Make(observation)
	return observation
}

func (c *CloseCauses) snapshot() *closeCauseReport {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.causes) == 0 {
		return nil
	}
	if c.report == nil {
		c.report = &closeCauseReport{causes: slices.Clone(c.causes)}
	}
	return c.report
}

func (c *CloseCauses) Err() error {
	if c == nil {
		return ErrInvalid
	}
	if report := c.snapshot(); report != nil {
		return report
	}
	return nil
}

// Join preserves original failure identities across close compositions. A
// conclusion or an already observed failure cannot become another occurrence.
func (c *CloseCauses) Join(observed ...error) error {
	if c == nil {
		return errors.Join(append([]error{ErrInvalid}, observed...)...)
	}
	joined := localCloseError{causes: c.snapshot()}
	for _, err := range observed {
		joined.include(err)
	}
	return newLocalCloseError(joined.status, joined.additional, joined.causes)
}

func (e *localCloseError) include(err error) {
	switch original := err.(type) {
	case nil:
	case closeConclusion:
		e.status |= original.status
	case *localCloseError:
		e.status |= original.status
		e.additional = append(e.additional, original.additional...)
		e.causes = e.causes.merge(original.causes)
	case *closeCauseReport:
		e.causes = e.causes.merge(original)
	default:
		e.additional = append(e.additional, err)
	}
}

type closeDiagnostic struct {
	detail string
	local  localCloseError
}

// Snapshot only new leaves outside the state lock. Child reports already
// own their diagnostics, and displaying them must never re-enter a plugin.
func captureCloseFailure(err error) *closeDiagnostic {
	if err == nil {
		return nil
	}
	failure := new(closeDiagnostic)
	failure.local.include(err)
	for i, cause := range failure.local.additional {
		failure.local.additional[i] = CaptureError(cause)
	}
	failure.detail = boundedDiagnostic(failure.local.Error())
	return failure
}

// Parent callbacks and release proofs can observe the same child failure. Copy
// its original leaf identities, so nesting owners cannot multiply error trees.
func (c *CloseCauses) record(resource string, local localCloseError) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if local.causes != nil {
		for _, original := range local.causes.causes {
			if !slices.Contains(c.causes, original) {
				c.causes = append(c.causes, original)
				c.report = nil
			}
		}
	}
	for _, failure := range local.additional {
		c.causes = append(c.causes, &closeCause{resource: resource, cause: failure})
		c.report = nil
	}
}

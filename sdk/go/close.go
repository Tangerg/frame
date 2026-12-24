package frame

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"sync/atomic"
	"weak"

	"github.com/samber/lo"
)

const (
	MaxCloseFailures     = 32
	cancellationResource = "cancellation"
)

// Close is one retirement, shared by its copies. It settles once no cleanup is
// running, even if a release is still unconfirmed.
type Close struct{ *closeOperation }

func (c Close) Valid() bool { return c.closeOperation != nil }

type closeOperation struct {
	lifetime   *lifetimeRecord
	id         uint64
	cancelling int
	cleaning   int
}

func (l *lifetimeRecord) BeginClose(cause error) Close {
	if l == nil {
		return Close{}
	}
	if cause == nil {
		cause = ErrClosed
	}
	l.Cancel(cause)
	l.mu.Lock()
	if l.closing != nil {
		result := l.closing
		l.mu.Unlock()
		return Close{result}
	}
	cause = context.Cause(l.ctx)
	operation := &closeOperation{lifetime: l, id: closeSequence.Add(1), cancelling: 1}
	l.closing = operation
	stop := l.stopParent
	l.stopParent = nil
	work := slices.Collect(maps.Keys(l.work))
	var cancellations []func(error)
	for _, entry := range l.resources {
		if notify := entry.takeCancellation(); notify != nil {
			cancellations = append(cancellations, notify)
		}
	}
	l.mu.Unlock()
	for _, item := range work {
		item.cancel(cause)
	}
	go operation.notifyCancellations(cancellations, cause)
	if stop != nil {
		stop()
	}
	return Close{operation}
}

func (c *closeOperation) notifyCancellations(cancellations []func(error), cause error) {
	l := c.lifetime
	var notify func(error)
	defer func() {
		if notify != nil {
			go c.notifyCancellations(cancellations, cause)
		}
	}()
	for len(cancellations) != 0 {
		notify, cancellations[0] = cancellations[0], nil
		cancellations = cancellations[1:]
		l.notifyCancellation(cancellationResource, notify, cause)
		notify = nil
	}
	c.finishCancellation()
}

func (l *lifetimeRecord) notifyCancellation(name string, cancel func(error), cause error) {
	err := ErrCallbackExited
	defer func() {
		if err != nil {
			failure := captureCloseFailure(err)
			l.mu.Lock()
			l.recordFailureLocked(name, failure)
			l.mu.Unlock()
		}
	}()
	err = invokeCancel(cancel, cause)
}

func (c *closeOperation) finishCancellation() {
	l := c.lifetime
	l.mu.Lock()
	c.cancelling--
	l.startReleaseLocked()
	l.mu.Unlock()
}

func (c *closeOperation) drainedLocked() bool {
	return c != nil && c.cancelling == 0 && len(c.lifetime.work) == 0
}

func (l *lifetimeRecord) startReleaseLocked() {
	if !l.closing.drainedLocked() {
		return
	}
	for _, entry := range l.resources {
		l.startCleanupLocked(entry)
	}
	l.settleCleanupLocked()
}

func (c *closeOperation) releasedLocked() bool {
	return c.drainedLocked() && len(c.lifetime.resources) == 0
}

func (c *closeOperation) settledLocked() bool {
	return c.drainedLocked() && c.cleaning == 0
}

func (l *lifetimeRecord) settleCleanupLocked() {
	if !l.closing.settledLocked() {
		return
	}
	l.signalLocked()
	if len(l.resources) != 0 {
		return
	}
	l.resources = nil
	l.work = nil
	l.causes = weak.Pointer[CloseCauses]{}
	terminal, cancel := context.WithCancelCause(context.Background())
	cancel(ErrClosed)
	l.ctx = terminal
	l.cancelContext = cancel
	l.parentDone = nil
}

func (l *lifetimeRecord) startCleanupLocked(entry *resourceEntry) {
	if !l.closing.drainedLocked() || entry.consumers != 0 || entry.cleanup != cleanupPending || entry.released {
		return
	}
	entry.cleanup = cleanupRunning
	l.closing.cleaning++
	go l.closeResource(context.WithoutCancel(l.ctx), entry)
}

func (l *lifetimeRecord) forgetResourceLocked(entry *resourceEntry) {
	for _, dependency := range entry.dependencies {
		dependency.consumers--
		l.startCleanupLocked(dependency)
	}
	entry.resource = Resource{}
	entry.dependencies = nil
	last := len(l.resources) - 1
	l.resources[entry.index] = l.resources[last]
	l.resources[entry.index].index = entry.index
	l.resources[last] = nil
	l.resources = l.resources[:last]
}

func (l *lifetimeRecord) closeResource(ctx context.Context, entry *resourceEntry) {
	state, err := ResourceUnconfirmed, ErrCallbackExited
	defer func() { l.finishResource(entry, state, err) }()
	state, err = invokeResourceClose(ctx, entry.resource.Close)
}

func (l *lifetimeRecord) finishResource(entry *resourceEntry, state ReleaseState, err error) {
	failure := captureCloseFailure(err)
	l.mu.Lock()
	defer l.mu.Unlock()
	entry.cleanup = cleanupFinished
	entry.resource.Close = nil
	l.closing.cleaning--
	if state == ResourceReleased {
		entry.released = true
	}
	l.recordFailureLocked(entry.resource.Name, failure)
	if entry.released {
		l.forgetResourceLocked(entry)
	}
	l.settleCleanupLocked()
}

func (l *lifetimeRecord) recordFailureLocked(name string, failure *closeDiagnostic) {
	if failure == nil {
		return
	}
	if observation := l.causes.Value(); observation != nil {
		observation.record(name, failure.local)
	}
	if len(l.failures) == MaxCloseFailures {
		l.omittedFailures++
		return
	}
	l.failures = append(l.failures, CloseFailure{Resource: name, Detail: failure.detail})
}

func (c *closeOperation) outcomeLocked() CloseOutcome {
	l := c.lifetime
	pending := lo.FilterMap(l.resources, func(entry *resourceEntry, _ int) (string, bool) { return entry.resource.Name, !entry.released })
	return CloseOutcome{ID: c.id, Released: c.releasedLocked(), ActiveWork: len(l.work), Failures: slices.Clone(l.failures), OmittedFailures: l.omittedFailures, Pending: pending}
}

func (c *closeOperation) Outcome() CloseOutcome {
	if c == nil {
		return CloseOutcome{}
	}
	c.lifetime.mu.Lock()
	defer c.lifetime.mu.Unlock()
	return c.outcomeLocked()
}

var errNoCloseOperation = fmt.Errorf("%w: the CloseOperation is empty", ErrInvalid)

func (c *closeOperation) ReleaseProof() (ReleaseProof, error) {
	if c == nil || c.lifetime == nil {
		return ReleaseProof{}, errNoCloseOperation
	}
	c.lifetime.mu.Lock()
	defer c.lifetime.mu.Unlock()
	if !c.releasedLocked() {
		return ReleaseProof{}, ErrUnconfirmedRelease
	}
	return ReleaseProof{CloseID: c.id}, nil
}

// Wait returns once the close settles. An interrupted wait returns the
// current outcome with the caller's cancellation. Neither carries the
// original resource errors: observe those with CloseCauses.
func (c *closeOperation) Wait(ctx context.Context) (CloseOutcome, error) {
	return c.wait(ctx, true)
}

// WaitReleased returns only once every resource is proved released.
func (c *closeOperation) WaitReleased(ctx context.Context) (CloseOutcome, error) {
	return c.wait(ctx, false)
}

func (c *closeOperation) wait(ctx context.Context, allowPending bool) (CloseOutcome, error) {
	if c == nil {
		return CloseOutcome{}, errNoCloseOperation
	}
	l := c.lifetime
	var waitErr error
	for {
		l.mu.Lock()
		settled := c.releasedLocked() || (allowPending && c.settledLocked())
		if settled || waitErr != nil {
			outcome := c.outcomeLocked()
			l.mu.Unlock()
			if settled {
				return outcome, outcome.Err()
			}
			return outcome, newLocalCloseError(outcome.status(), []error{waitErr}, nil)
		}
		changed := l.changedLocked()
		l.mu.Unlock()
		select {
		case <-changed:
		case <-ctx.Done():
			waitErr = ContextError(ctx)
		}
	}
}

func (l *lifetimeRecord) Close(ctx context.Context) (CloseOutcome, error) {
	if l == nil {
		return CloseOutcome{}, errNoLifetime
	}
	causes := l.ObserveCloseCauses()
	outcome, err := l.BeginClose(ErrClosed).Wait(ctx)
	return outcome, causes.Join(err)
}

var closeSequence atomic.Uint64

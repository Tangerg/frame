package frame

import (
	"context"
	"maps"
	"slices"
	"strings"
	"sync/atomic"
	"unicode/utf8"
	"weak"

	"github.com/samber/lo"
)

const (
	// Close evidence is retained in terminal handles and wire reports, so its
	// size cannot grow with the number or verbosity of failing resources.
	maxCloseFailures        = 32
	maxCloseDiagnosticBytes = 2048
	cancellationResource    = "cancellation"
)

// Close is one owned retirement, independent of all callers waiting for it.
// It settles once no cleanup is running, even if some release is unconfirmed.
// Copies observe the original operation without copying its mutable progress.
type Close struct{ *closeOperation }

// Valid reports whether the handle names a retirement; the zero Close does not.
func (c Close) Valid() bool { return c.closeOperation != nil }

type closeOperation struct {
	lifetime *lifetimeRecord
	id       uint64
	// releasing starts after all work has drained; ready then holds the
	// resources whose consumers have all been released.
	releasing bool
	ready     []*resourceEntry
	running   int
	// Late registrations notify synchronously even if their Work is finished
	// through another copy of its handle while the notification is running.
	lateCancellations int
}

func (l *lifetimeRecord) BeginClose(cause error) Close {
	if l == nil {
		return Close{}
	}
	if cause == nil {
		cause = ErrClosed
	}
	// Late acquisitions must see the original cause as soon as close is visible.
	l.Cancel(cause)
	l.mu.Lock()
	if l.closing != nil {
		result := l.closing
		l.mu.Unlock()
		return Close{result}
	}
	cause = context.Cause(l.ctx)
	operation := &closeOperation{lifetime: l, id: closeSequence.Add(1)}
	l.closing = operation
	work := slices.Collect(maps.Keys(l.work))
	cancellations := lo.FilterMap(l.resources, func(entry *resourceEntry, _ int) (func(error), bool) {
		return entry.resource.Cancel, entry.resource.Cancel != nil
	})
	l.signalLocked()
	l.mu.Unlock()
	for _, item := range work {
		item.cancel(cause)
	}
	go operation.retire(cancellations, cause)
	return Close{operation}
}

func (c *closeOperation) retire(cancellations []func(error), cause error) {
	l := c.lifetime
	var notify func(error)
	defer func() {
		if notify != nil {
			// A callback can exit its goroutine. Resume at the next notice,
			// after the abandoned notice has published its diagnostic.
			go c.retire(cancellations, cause)
		}
	}()
	for len(cancellations) != 0 {
		notify, cancellations = cancellations[0], cancellations[1:]
		l.notifyCancellation(cancellationResource, notify, cause)
		notify = nil
	}
	c.awaitWork()
	l.releaseResources(c)
}

func (l *lifetimeRecord) notifyCancellation(name string, cancel func(error), cause error) {
	err := ErrCallbackExited
	defer func() {
		if err != nil {
			detail := closeFailureDetail(err)
			l.mu.Lock()
			l.recordFailureLocked(name, detail, err)
			l.mu.Unlock()
		}
	}()
	err = invokeCancel(cancel, cause)
}

func (c *closeOperation) finishLateCancellation() {
	l := c.lifetime
	l.mu.Lock()
	c.lateCancellations--
	l.signalLocked()
	l.mu.Unlock()
}

func (c *closeOperation) awaitWork() {
	l := c.lifetime
	for {
		l.mu.Lock()
		if len(l.work) == 0 && c.lateCancellations == 0 {
			l.mu.Unlock()
			return
		}
		changed := l.changedLocked()
		l.mu.Unlock()
		<-changed
	}
}

// releaseResources closes resources in dependency order, each as soon as its
// consumers have been released, until every release is proved.
func (l *lifetimeRecord) releaseResources(operation *closeOperation) {
	l.mu.Lock()
	operation.releasing = true
	for _, entry := range l.resources {
		l.enqueueResourceLocked(entry)
	}
	l.signalLocked()
	l.mu.Unlock()
	for {
		l.mu.Lock()
		if len(l.resources) == 0 {
			stop := l.releaseLocked()
			l.mu.Unlock()
			if stop != nil {
				stop()
			}
			return
		}
		ready := operation.startReadyLocked()
		changed := l.changedLocked()
		l.mu.Unlock()
		for _, entry := range ready {
			go l.closeResource(entry)
		}
		<-changed
	}
}

func (c *closeOperation) startReadyLocked() []*resourceEntry {
	ready := c.ready
	c.ready = nil
	started := ready[:0]
	for _, entry := range ready {
		if entry.released {
			continue
		}
		entry.cleanup = cleanupRunning
		c.running++
		started = append(started, entry)
	}
	if len(ready) > 0 {
		c.lifetime.signalLocked()
	}
	return started
}

func (l *lifetimeRecord) releaseLocked() func() bool {
	l.released = true
	l.resources = nil
	l.work = nil
	l.causes = weak.Pointer[CloseCauses]{}
	terminal, cancel := context.WithCancelCause(context.Background())
	cancel(ErrClosed)
	l.ctx = terminal
	l.cancelContext = cancel
	l.parentDone = nil
	l.signalLocked()
	stop := l.stopParent
	l.stopParent = nil
	return stop
}

func (l *lifetimeRecord) enqueueResourceLocked(entry *resourceEntry) {
	if l.closing != nil && l.closing.releasing && entry.consumers == 0 && entry.cleanup == cleanupPending && !entry.released {
		l.closing.ready = append(l.closing.ready, entry)
	}
}

// Only the original release transition updates both the graph and its ready
// index. A running cleanup keeps its dependency holds even after late proof.
func (l *lifetimeRecord) forgetResourceLocked(entry *resourceEntry) {
	for _, dependency := range entry.dependencies {
		dependency.consumers--
		l.enqueueResourceLocked(dependency)
	}
	entry.resource = Resource{Name: entry.resource.Name}
	entry.dependencies = nil
	last := len(l.resources) - 1
	l.resources[entry.index] = l.resources[last]
	l.resources[entry.index].index = entry.index
	l.resources[last] = nil
	l.resources = l.resources[:last]
}

func (l *lifetimeRecord) closeResource(entry *resourceEntry) {
	l.mu.Lock()
	closeResource := entry.resource.Close
	ctx := context.WithoutCancel(l.ctx)
	l.mu.Unlock()
	state, err := ResourceUnconfirmed, ErrCallbackExited
	defer func() { l.finishResource(entry, state, err) }()
	state, err = invokeResourceClose(ctx, closeResource)
}

func (l *lifetimeRecord) finishResource(entry *resourceEntry, state ReleaseState, err error) {
	detail := closeFailureDetail(err)
	l.mu.Lock()
	defer l.mu.Unlock()
	entry.cleanup = cleanupFinished
	l.closing.running--
	if state == ResourceReleased {
		entry.released = true
	}
	if err != nil {
		l.recordFailureLocked(entry.resource.Name, detail, err)
	}
	if entry.released {
		l.forgetResourceLocked(entry)
	}
	l.signalLocked()
}

func (l *lifetimeRecord) recordFailureLocked(name, detail string, cause error) {
	if observation := l.causes.Value(); observation != nil {
		observation.record(name, cause)
	}
	if len(l.failures) == maxCloseFailures {
		l.omittedFailures++
		return
	}
	l.failures = append(l.failures, CloseFailure{Resource: name, Detail: detail})
}

func (l *lifetimeRecord) outcomeLocked(id uint64) CloseOutcome {
	pending := lo.FilterMap(l.resources, func(entry *resourceEntry, _ int) (string, bool) { return entry.resource.Name, !entry.released })
	return CloseOutcome{ID: id, Released: l.released, ActiveWork: len(l.work), Failures: slices.Clone(l.failures), OmittedFailures: l.omittedFailures, Pending: pending}
}

func (c *closeOperation) Outcome() CloseOutcome {
	if c == nil {
		return CloseOutcome{}
	}
	c.lifetime.mu.Lock()
	defer c.lifetime.mu.Unlock()
	return c.lifetime.outcomeLocked(c.id)
}

func (c *closeOperation) ReleaseProof() (ReleaseProof, error) {
	if c == nil || c.lifetime == nil {
		return ReleaseProof{}, ErrInvalid
	}
	c.lifetime.mu.Lock()
	defer c.lifetime.mu.Unlock()
	if !c.lifetime.released {
		return ReleaseProof{}, ErrUnconfirmedRelease
	}
	return ReleaseProof{CloseID: c.id}, nil
}

// Wait reports bounded evidence from the original close. Resource causes belong
// to an explicit CloseCauses observation, so retaining this terminal operation
// cannot retain arbitrary plugin objects through an error chain.
func (c *closeOperation) Wait(ctx context.Context) (CloseOutcome, error) {
	return c.wait(ctx, true)
}

// WaitReleased stays with the original close while it waits for external proof.
func (c *closeOperation) WaitReleased(ctx context.Context) (CloseOutcome, error) {
	return c.wait(ctx, false)
}

func (c *closeOperation) wait(ctx context.Context, allowPending bool) (CloseOutcome, error) {
	if c == nil {
		return CloseOutcome{}, ErrInvalid
	}
	l := c.lifetime
	var waitErr error
	for {
		l.mu.Lock()
		// Late proof can unlock another cleanup before the next observation.
		idle := c.releasing && c.running == 0 && len(c.ready) == 0 && len(l.resources) > 0
		settled := l.released || (allowPending && idle)
		if settled || waitErr != nil {
			outcome := l.outcomeLocked(c.id)
			l.mu.Unlock()
			if settled {
				return outcome, outcome.Err()
			}
			return outcome, waitErr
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
		return CloseOutcome{}, ErrInvalid
	}
	causes := l.ObserveCloseCauses()
	outcome, err := l.BeginClose(ErrClosed).Wait(ctx)
	return outcome, causes.Join(err)
}

var closeSequence atomic.Uint64

// Callers format outside the state lock: an error's Error method may call back
// into the resource owner that holds this Lifetime.
func closeFailureDetail(err error) string {
	if err == nil {
		return ""
	}
	return BoundedDiagnostic(err.Error())
}

func BoundedDiagnostic(text string) string {
	text = strings.ToValidUTF8(text, string(utf8.RuneError))
	if len(text) > maxCloseDiagnosticBytes {
		text = text[:maxCloseDiagnosticBytes]
		for !utf8.ValidString(text) {
			text = text[:len(text)-1]
		}
		return strings.Clone(text)
	}
	return text
}

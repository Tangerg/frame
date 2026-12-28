package frame

import (
	"context"
	"fmt"
	"sync"
	"weak"
)

var (
	errNoLifetime     = fmt.Errorf("%w: the Lifetime is empty", ErrInvalid)
	errLifetimeClosed = fmt.Errorf("%w: the Lifetime", ErrClosed)
)

type LifetimeLimits struct {
	MaxWork      int
	MaxResources int
}

// Lifetime owns work and resources that end together. Closing it cancels its
// context, waits for the work and then releases the resources. Copies share its
// state.
type Lifetime struct{ *lifetimeRecord }

type LifetimeID struct{ owner *lifetimeRecord }

func (l *lifetimeRecord) Identity() LifetimeID { return LifetimeID{l} }

type lifetimeRecord struct {
	domain          *LifetimeDomain
	mu              sync.Mutex
	ctx             context.Context
	cancelContext   context.CancelCauseFunc
	parentDone      <-chan struct{}
	stopParent      func() bool
	changed         chan struct{}
	work            map[*workInterval]struct{}
	holds           int
	resources       []*resourceEntry
	limits          LifetimeLimits
	closing         *closeOperation
	causes          weak.Pointer[CloseCauses]
	failures        []CloseFailure
	omittedFailures uint64
}

const (
	DefaultLifetimeWork      = 4096
	DefaultLifetimeResources = 4096
)

func NewLifetime(parent context.Context) Lifetime {
	lifetime, err := NewLifetimeWithLimits(parent, LifetimeLimits{})
	if err != nil {
		panic(err)
	}
	return lifetime
}

// NewLifetimeWithLimits counts a resource until its release is proved, even
// after its cleanup returned.
func NewLifetimeWithLimits(parent context.Context, limits LifetimeLimits) (Lifetime, error) {
	var err error
	if limits.MaxWork, err = ResolveLimit("MaxWork", limits.MaxWork, DefaultLifetimeWork); err != nil {
		return Lifetime{}, err
	}
	if limits.MaxResources, err = ResolveLimit("MaxResources", limits.MaxResources, DefaultLifetimeResources); err != nil {
		return Lifetime{}, err
	}
	ctx, cancel := context.WithCancelCause(parent)
	parentDone := parent.Done()
	cancelContext := func(cause error) {
		if isClosed(parentDone) {
			cause = context.Cause(parent)
		}
		cancel(cause)
	}
	l := &lifetimeRecord{ctx: ctx, cancelContext: cancelContext, parentDone: parentDone, work: make(map[*workInterval]struct{}), limits: limits}
	stop := context.AfterFunc(parent, func() { l.BeginClose(context.Cause(parent)) })
	l.mu.Lock()
	if l.closing != nil {
		l.mu.Unlock()
		stop()
	} else {
		l.stopParent = stop
		l.mu.Unlock()
	}
	return Lifetime{l}, nil
}

func (l Lifetime) Valid() bool { return l.lifetimeRecord != nil }

func (l *lifetimeRecord) Context() context.Context {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.ctx
}

func (l *lifetimeRecord) IsClosing() bool {
	if l == nil {
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.closingLocked()
}

func (l *lifetimeRecord) closingLocked() bool {
	return l.closing != nil || l.ctx.Err() != nil || isClosed(l.parentDone)
}

func (l *lifetimeRecord) CloseOutcome() (CloseOutcome, bool) {
	if l == nil {
		return CloseOutcome{}, false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closing == nil {
		return CloseOutcome{}, false
	}
	return l.closing.outcomeLocked(), true
}

func (l *lifetimeRecord) Cancel(cause error) {
	if l == nil {
		return
	}
	l.mu.Lock()
	cancel := l.cancelContext
	l.mu.Unlock()
	cancel(cause)
}

func (l *lifetimeRecord) changedLocked() <-chan struct{} {
	if l.changed == nil {
		l.changed = make(chan struct{})
	}
	return l.changed
}

func (l *lifetimeRecord) signalLocked() {
	if l.changed != nil {
		close(l.changed)
		l.changed = nil
	}
}

func isClosed(signal <-chan struct{}) bool {
	select {
	case <-signal:
		return true
	default:
		return false
	}
}

package frame

import (
	"context"
	"fmt"
)

// workKind separates a Lifetime's own work, which closing cancels, from a
// consumer's hold, which retirement drains before it closes anything.
type workKind uint8

const (
	ownWork workKind = iota
	consumerHold
)

// Lifetime membership owns completion, so copying a handle cannot reopen
// finished work or release another interval's capacity. The zero Work is
// unissued: finishing it does nothing and it owns no resource.
type Work struct {
	interval *workInterval
}

type workInterval struct {
	lifetime *lifetimeRecord
	ctx      context.Context
	cancel   context.CancelCauseFunc
	kind     workKind
}

func (l *lifetimeRecord) Enter(ctx context.Context) (Work, error) {
	return l.enter(ctx, ownWork)
}

// Hold registers a consumer that retirement drains instead of cancelling. Its
// context ends only when the Lifetime itself begins closing.
func (l *lifetimeRecord) Hold() (Work, error) {
	return l.enter(context.Background(), consumerHold)
}

func (l *lifetimeRecord) enter(ctx context.Context, kind workKind) (Work, error) {
	if l == nil {
		return Work{}, ErrInvalid
	}
	if err := ContextError(ctx); err != nil {
		return Work{}, err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closingLocked() {
		return Work{}, ErrClosed
	}
	if len(l.work) >= l.limits.MaxWork {
		return Work{}, fmt.Errorf("%w: lifetime work", ErrCapacity)
	}
	child, cancel := context.WithCancelCause(ctx)
	work := &workInterval{lifetime: l, ctx: child, cancel: cancel, kind: kind}
	l.work[work] = struct{}{}
	if kind == consumerHold {
		l.holds++
	}
	return Work{interval: work}, nil
}

// AwaitUnheld waits until the Lifetime has no consumer holds.
func (l *lifetimeRecord) AwaitUnheld(ctx context.Context) error {
	if l == nil {
		return ErrInvalid
	}
	for {
		stopped := ContextError(ctx)
		l.mu.Lock()
		if l.holds == 0 {
			l.mu.Unlock()
			return nil
		}
		if stopped != nil {
			l.mu.Unlock()
			return stopped
		}
		changed := l.changedLocked()
		l.mu.Unlock()
		select {
		case <-changed:
		case <-ctx.Done():
		}
	}
}

func (w Work) Valid() bool { return w.interval != nil }

func (w Work) Context() context.Context { return w.interval.ctx }

func (w Work) Finish() {
	if w.interval == nil {
		return
	}
	interval := w.interval
	l := interval.lifetime
	l.mu.Lock()
	if _, active := l.work[interval]; !active {
		l.mu.Unlock()
		return
	}
	delete(l.work, interval)
	if interval.kind == consumerHold {
		l.holds--
		if l.holds == 0 {
			l.signalLocked()
		}
	}
	l.startReleaseLocked()
	l.mu.Unlock()
	interval.cancel(ErrClosed)
}

// Own accepts a late resource only while the work which acquired it is still
// registered. Retirement waits for that work before walking its resources.
func (w Work) Own(resource Resource, dependencies ...ResourceHandle) (ResourceHandle, error) {
	if w.interval == nil {
		return ResourceHandle{}, ErrInvalid
	}
	l := w.interval.lifetime
	l.mu.Lock()
	if _, active := l.work[w.interval]; !active {
		l.mu.Unlock()
		return ResourceHandle{}, ErrClosed
	}
	handle, err := l.ownLocked(resource, dependencies)
	closing := l.closing
	if err != nil || closing == nil || resource.Cancel == nil {
		l.mu.Unlock()
		return handle, err
	}
	closing.notifications++
	name := handle.entry.resource.Name
	notify := handle.entry.takeCancellation()
	cause := context.Cause(l.ctx)
	l.mu.Unlock()
	defer closing.finishCancellation()
	l.notifyCancellation(name, notify, cause)
	return handle, nil
}

func (w Work) Cleanup(name string, closeResource func() error, dependencies ...ResourceHandle) (ResourceHandle, error) {
	return w.Own(cleanupResource(name, closeResource), dependencies...)
}
func (l *lifetimeRecord) Go(ctx context.Context, run func(context.Context)) error {
	if run == nil {
		return ErrInvalid
	}
	work, err := l.Enter(ctx)
	if err != nil {
		return err
	}
	go func() { defer work.Finish(); run(work.Context()) }()
	return nil
}

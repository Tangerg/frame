package frame

import (
	"context"
	"fmt"
)

type workKind uint8

const (
	ownWork workKind = iota
	consumerHold
)

// Work is one admitted interval, shared by its copies. Finishing the zero
// Work does nothing.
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

// Hold registers a consumer that closing waits for and never cancels.
func (l *lifetimeRecord) Hold() (Work, error) {
	return l.enter(context.Background(), consumerHold)
}

func (l *lifetimeRecord) enter(ctx context.Context, kind workKind) (Work, error) {
	if l == nil {
		return Work{}, errNoLifetime
	}
	if err := ContextError(ctx); err != nil {
		return Work{}, err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closingLocked() {
		return Work{}, errLifetimeClosed
	}
	if len(l.work) >= l.limits.MaxWork {
		return Work{}, fmt.Errorf("%w: the lifetime can have %d work intervals at the same time", ErrCapacity, l.limits.MaxWork)
	}
	child, cancel := context.WithCancelCause(ctx)
	work := &workInterval{lifetime: l, ctx: child, cancel: cancel, kind: kind}
	l.work[work] = struct{}{}
	if kind == consumerHold {
		l.holds++
	}
	return Work{interval: work}, nil
}

func (l *lifetimeRecord) AwaitUnheld(ctx context.Context) error {
	if l == nil {
		return errNoLifetime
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

// Own accepts a resource while this work is unfinished, even after the
// Lifetime began closing.
func (w Work) Own(resource Resource, dependencies ...ResourceHandle) (ResourceHandle, error) {
	if w.interval == nil {
		return ResourceHandle{}, fmt.Errorf("%w: the Work is empty", ErrInvalid)
	}
	l := w.interval.lifetime
	l.mu.Lock()
	if _, active := l.work[w.interval]; !active {
		l.mu.Unlock()
		return ResourceHandle{}, fmt.Errorf("%w: the Work has finished", ErrClosed)
	}
	handle, err := l.ownLocked(resource, dependencies)
	closing := l.closing
	if err != nil || closing == nil || resource.Cancel == nil {
		l.mu.Unlock()
		return handle, err
	}
	closing.cancelling++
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
		return fmt.Errorf("%w: the function to run is nil", ErrInvalid)
	}
	work, err := l.Enter(ctx)
	if err != nil {
		return err
	}
	go func() { defer work.Finish(); run(work.Context()) }()
	return nil
}

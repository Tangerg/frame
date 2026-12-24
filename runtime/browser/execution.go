package browser

import (
	"context"
	"errors"
	"fmt"

	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
)

type browserExecution struct {
	exitState
	session    *realmSession
	setup      framehost.Setup
	attempt    framehost.Attempt
	protection *framehost.AttemptProtection
	resource   frame.ResourceHandle
	plan       LocalPlan

	offered      bool
	reportDigest framevalue.Digest
	prepared     chan []frame.ExportValue

	owner frame.Lifetime
	uses  []*browserUse

	projectionBytes int64
}

const executionResourcePrefix = "browser execution "

func (b *Bridge) Prepare(ctx context.Context, setup framehost.Setup) ([]frame.ExportValue, error) {
	if !b.config.Host.OwnsSetup(setup) {
		return nil, fmt.Errorf("%w: the Setup belongs to another Host than the Bridge", framehost.ErrFenced)
	}
	entry, err := b.register(ctx, setup)
	if err != nil {
		return nil, err
	}
	if err := entry.protection.Approve(ctx); err != nil {
		return nil, err
	}
	b.mu.Lock()
	entry.offered = true
	entry.session.advanceProjection()
	b.mu.Unlock()
	select {
	case exports := <-entry.prepared:
		return exports, nil
	case <-ctx.Done():
		return nil, frame.ContextError(ctx)
	}
}

func (b *Bridge) register(ctx context.Context, setup framehost.Setup) (*browserExecution, error) {
	unit, err := b.plannedUnit(ctx, setup)
	if err != nil {
		return nil, err
	}
	attempt := framehost.NewAttempt(setup, string(setup.Realm()))
	entry := &browserExecution{
		session: b.sessionForRealm(setup.Realm()), setup: setup, attempt: attempt,
		protection: framehost.NewAttemptProtection(b.store, attempt),
		plan:       LocalPlan{ExecutionID: attempt.ID, Unit: unit},
		prepared:   make(chan []frame.ExportValue, 1),
		owner:      frame.NewLifetime(context.Background()),
	}
	entry.resource, err = setup.Own(frame.Resource{
		Name:   executionResourcePrefix + attempt.ID,
		Cancel: func(error) { b.fence(entry.session, &entry.exitState) },
		Close:  func(wait context.Context) (frame.ReleaseState, error) { return b.closeExecution(wait, entry) },
	})
	if err != nil {
		return nil, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if entry.session.sealed {
		return nil, errRealmSealed
	}
	if b.pendingExecutionsLocked() >= b.config.MaxPending {
		return nil, fmt.Errorf("%w: MaxPending is %d", frame.ErrCapacity, b.config.MaxPending)
	}
	if entry.projectionBytes, err = b.reserveProjectionLocked(entry.session, entry.plan); err != nil {
		return nil, err
	}
	entry.session.executions[attempt.ID] = entry
	return entry, nil
}

func (b *Bridge) pendingExecutionsLocked() int {
	pending := 0
	for _, session := range b.sessions {
		pending += len(session.executions)
	}
	return pending
}

func (b *Bridge) removeExecution(entry *browserExecution) {
	b.mu.Lock()
	defer b.mu.Unlock()
	session := entry.session
	if session.executions[entry.attempt.ID] != entry {
		return
	}
	delete(session.executions, entry.attempt.ID)
	session.projectionBytes -= entry.projectionBytes
	b.reapRealmLocked(session)
}

const (
	unadmittedExitKind     = "not-admitted"
	unadmittedExitEvidence = `{"admitted":false}`
)

func (b *Bridge) closeExecution(ctx context.Context, entry *browserExecution) (frame.ReleaseState, error) {
	b.mu.Lock()
	admitted := entry.admitted
	b.mu.Unlock()
	if admitted {
		return frame.ResourceUnconfirmed, nil
	}
	if err := entry.protection.Settle(ctx, entry.attempt.LocalExit(unadmittedExitKind, unadmittedExitEvidence)); err != nil {
		return frame.ResourceUnconfirmed, err
	}
	b.removeExecution(entry)
	return frame.ResourceReleased, nil
}

func (b *Bridge) retireExecution(ctx context.Context, entry *browserExecution) error {
	if err := b.withdrawExecution(ctx, entry); err != nil {
		return err
	}
	state, err := b.closeExecution(ctx, entry)
	if state != frame.ResourceReleased {
		return err
	}
	return entry.resource.ConfirmReleased(nil)
}

func (b *Bridge) withdrawExecution(ctx context.Context, entry *browserExecution) error {
	err := b.config.Host.RetireInstance(ctx, entry.attempt.ID)
	if errors.Is(err, framehost.ErrUnavailable) {
		return nil
	}
	return err
}

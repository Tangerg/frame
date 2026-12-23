package browser

import (
	"context"
	"errors"
	"fmt"

	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
)

// browserExecution is one approved preparation of a Unit in a Realm. Bridge.mu
// guards the fields that change.
type browserExecution struct {
	exitState
	session    *realmSession
	setup      framehost.Setup
	attempt    framehost.Attempt
	protection *framehost.AttemptProtection
	resource   frame.ResourceHandle
	plan       LocalPlan

	offered bool
	// ready identifies the accepted report, whose exports prepared delivers.
	ready    framevalue.Digest
	prepared chan []frame.ExportValue

	// owner holds the root Uses. They cannot belong to the Setup's own lifetime,
	// because a Use of this very execution would then wait for itself.
	owner frame.Lifetime
	// uses keeps registration order: a Use follows the one it is delegated through.
	uses         []*browserUse
	publications commands[framehost.Publication]

	projectionBytes int64
}

const executionResourcePrefix = "browser execution "

func (b *Bridge) Prepare(ctx context.Context, setup framehost.Setup) ([]frame.ExportValue, error) {
	if !b.config.Host.OwnsSetup(setup) {
		return nil, framehost.ErrFenced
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

// register gives the execution an owner before anything about it is written.
// Every later failure leaves its cleanup to the resource registered here.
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
		return nil, fmt.Errorf("%w: pending executions", frame.ErrCapacity)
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
		if session != nil {
			pending += len(session.executions)
		}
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

// An execution that never got its Runtime has run nothing, so the Host proves
// that exit alone and with a fixed document.
const (
	unadmittedExitKind     = "not-admitted"
	unadmittedExitEvidence = `{"admitted":false}`
)

// closeExecution runs once the execution is fenced, so its admission is final.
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

// retireExecution withdraws a fenced execution. One without a Runtime is also
// settled before this returns, and a repeated call retries that settlement.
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

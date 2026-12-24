package host

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
	"github.com/samber/lo"
)

// UseOwner reports which releases a business owner still holds. Held must read
// the committed records every time.
type UseOwner struct {
	ID   string
	Held func(context.Context, frame.InstallationID) ([]framevalue.Digest, error)
}

type RetainedDependency struct {
	OwnerID    string           `json:"ownerId"`
	Dependency frame.ReleaseRef `json:"dependency"`
}

type AdmissionLimits struct {
	MaxScopes    int
	MaxUseOwners int
}

const (
	defaultMaxScopes    = 4096
	defaultMaxUseOwners = 256
)

// Admission serializes new uses with installation changes and storage commits.
type Admission struct{ *admissionState }

type admissionState struct {
	slot   chan struct{}
	limits AdmissionLimits

	mu           sync.Mutex
	owners       []UseOwner
	ownersSealed bool
	scopes       map[scopeKey]*scopeState
	recovery     *recoveryReport
}

type recoveryReport struct {
	cause      error
	detail     func() string
	additional uint64
}

func (r *recoveryReport) Error() string {
	text := ErrRecoveryRequired.Error() + ": " + r.detail()
	if r.additional != 0 {
		text += fmt.Sprintf("; %d additional recovery reports", r.additional)
	}
	return text
}

func (r *recoveryReport) Unwrap() []error { return []error{ErrRecoveryRequired, r.cause} }

type admissionContextKey struct{}

type admissionKind string

const (
	mutationAdmission    admissionKind = "Admit"
	maintenanceAdmission admissionKind = "Maintenance"
)

type admissionProof struct {
	owner  *admissionState
	kind   admissionKind
	active atomic.Bool
}

func NewAdmission() Admission {
	admission, err := NewAdmissionWithLimits(AdmissionLimits{})
	if err != nil {
		panic(err)
	}
	return admission
}

// NewAdmissionWithLimits selects the default for a zero limit. A fenced scope
// still counts against MaxScopes.
func NewAdmissionWithLimits(limits AdmissionLimits) (Admission, error) {
	var err error
	if limits.MaxScopes, err = frame.ResolveLimit("MaxScopes", limits.MaxScopes, defaultMaxScopes); err != nil {
		return Admission{}, err
	}
	if limits.MaxUseOwners, err = frame.ResolveLimit("MaxUseOwners", limits.MaxUseOwners, defaultMaxUseOwners); err != nil {
		return Admission{}, err
	}
	return Admission{&admissionState{
		slot:   make(chan struct{}, 1),
		limits: limits,
		scopes: make(map[scopeKey]*scopeState),
	}}, nil
}

func (a *admissionState) acquire(ctx context.Context) (release func(), err error) {
	if a == nil {
		return nil, fmt.Errorf("%w: the Admission is empty", frame.ErrInvalid)
	}
	if err := frame.ContextError(ctx); err != nil {
		return nil, err
	}
	select {
	case a.slot <- struct{}{}:
	case <-ctx.Done():
		return nil, frame.ContextError(ctx)
	}
	release = func() { <-a.slot }
	if err := frame.ContextError(ctx); err != nil {
		release()
		return nil, err
	}
	return release, nil
}

// Admit runs apply alone: nothing else is admitted until it returns. The
// context that apply receives proves the admission and stops proving it when
// apply returns. apply must not call the Admission again or run plugin code.
func (a *admissionState) Admit(ctx context.Context, apply func(context.Context) error) error {
	return a.run(ctx, mutationAdmission, apply)
}

// Maintenance is Admit, except that it also works while recovery is required.
// apply may only settle existing operations, fence authority or release
// resources.
func (a *admissionState) Maintenance(ctx context.Context, apply func(context.Context) error) error {
	return a.run(ctx, maintenanceAdmission, apply)
}

func (a *admissionState) run(ctx context.Context, kind admissionKind, apply func(context.Context) error) error {
	if apply == nil {
		return errNoCallback
	}
	release, err := a.acquire(ctx)
	if err != nil {
		return err
	}
	defer release()
	if kind == mutationAdmission {
		if err := a.RecoveryError(); err != nil {
			return err
		}
	}
	proof := &admissionProof{owner: a, kind: kind}
	proof.active.Store(true)
	defer proof.active.Store(false)
	return apply(context.WithValue(ctx, admissionContextKey{}, proof))
}

func (a *admissionState) CheckAdmitted(ctx context.Context) error {
	return a.checkAdmission(ctx, mutationAdmission)
}

func (a *admissionState) CheckMaintenance(ctx context.Context) error {
	return a.checkAdmission(ctx, maintenanceAdmission)
}

func (a *admissionState) checkAdmission(ctx context.Context, kind admissionKind) error {
	if err := frame.ContextError(ctx); err != nil {
		return err
	}
	proof, ok := ctx.Value(admissionContextKey{}).(*admissionProof)
	if !ok || proof.owner != a || proof.kind != kind || !proof.active.Load() {
		return fmt.Errorf("%w: the call is not inside Admission.%s", frame.ErrInvalid, kind)
	}
	return nil
}

func (a *admissionState) RequireRecovery(cause error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if previous := a.recovery; previous != nil {
		next := *previous
		next.additional++
		a.recovery = &next
		return
	}
	if cause == nil {
		cause = ErrRecoveryRequired
	}
	a.recovery = &recoveryReport{cause: cause, detail: sync.OnceValue(func() string { return frame.Diagnostic(cause) })}
}

func (a *admissionState) recoveryFailure(cause error) error {
	a.RequireRecovery(cause)
	return errors.Join(ErrRecoveryRequired, cause)
}

// conclude runs one call into a store or an application. Nobody knows the
// effect of a call that panics or ends its goroutine, so it requires recovery.
func (a *admissionState) conclude(operation string, call func()) {
	returned := false
	defer func() {
		if !returned {
			a.RequireRecovery(fmt.Errorf("host: %s was interrupted", operation))
		}
	}()
	call()
	returned = true
}

func (a *admissionState) commit(operation string, write func() (CommitState, error)) (CommitState, error) {
	var state CommitState
	var err error
	a.conclude(operation, func() { state, err = write() })
	switch state {
	case Committed:
		return Committed, err
	case NotCommitted:
		if err == nil {
			err = fmt.Errorf("%w: the store refused %s", ErrUnavailable, operation)
		}
		return NotCommitted, err
	default:
		return CommitIndeterminate, a.recoveryFailure(err)
	}
}

func (a *admissionState) RecoveryError() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.recoveryErrorLocked()
}

func (a *admissionState) recoveryErrorLocked() error {
	if a.recovery == nil {
		return nil
	}
	return a.recovery
}

// Recover runs restore under Maintenance and ends the required recovery if
// restore succeeds. A failure that is reported meanwhile keeps it required.
func (a *admissionState) Recover(ctx context.Context, restore func(context.Context) error) error {
	if restore == nil {
		return errNoCallback
	}
	return a.Maintenance(ctx, func(ctx context.Context) error {
		a.mu.Lock()
		observed := a.recovery
		a.mu.Unlock()
		var err error
		a.conclude("the recovery", func() { err = restore(ctx) })
		if err != nil {
			a.RequireRecovery(err)
			return err
		}
		a.mu.Lock()
		defer a.mu.Unlock()
		if a.recovery != observed {
			return a.recoveryErrorLocked()
		}
		a.recovery = nil
		return nil
	})
}

func (a *admissionState) RegisterUseOwner(owner UseOwner) error {
	return a.registerUseOwners([]UseOwner{owner})
}

func (a *admissionState) registerUseOwners(owners []UseOwner) error {
	if len(owners) == 0 {
		return nil
	}
	for _, owner := range owners {
		if err := frame.ValidateName("use owner ID", owner.ID); err != nil {
			return err
		}
		if owner.Held == nil {
			return errNoCallback
		}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.ownersSealed {
		return fmt.Errorf("%w: use owners must be registered before the first change of an installation", frame.ErrClosed)
	}
	if len(owners) > a.limits.MaxUseOwners-len(a.owners) {
		return fmt.Errorf("%w: MaxUseOwners is %d", frame.ErrCapacity, a.limits.MaxUseOwners)
	}
	next := slices.Concat(a.owners, owners)
	slices.SortFunc(next, func(x, y UseOwner) int { return cmp.Compare(x.ID, y.ID) })
	for i := 1; i < len(next); i++ {
		if next[i-1].ID == next[i].ID {
			return fmt.Errorf("%w: duplicate use owner %s", frame.ErrInvalid, next[i].ID)
		}
	}
	a.owners = next
	return nil
}

// Retained also works while recovery is required. Unlike CheckUnused, it does
// not require recovery when a read fails.
func (a *admissionState) Retained(ctx context.Context, id frame.InstallationID) ([]RetainedDependency, error) {
	if err := frame.ContextError(ctx); err != nil {
		return nil, err
	}
	if err := id.Validate(); err != nil {
		return nil, err
	}
	a.mu.Lock()
	owners := a.owners
	a.mu.Unlock()
	return readRetained(ctx, owners, id)
}

func readRetained(ctx context.Context, owners []UseOwner, id frame.InstallationID) ([]RetainedDependency, error) {
	var result []RetainedDependency
	for _, owner := range owners {
		values, err := heldReleases(ctx, owner, id)
		if err != nil {
			return result, err
		}
		result = append(result, lo.Map(values, func(value frame.ReleaseRef, _ int) RetainedDependency {
			return RetainedDependency{OwnerID: owner.ID, Dependency: value}
		})...)
	}
	return result, nil
}

func heldReleases(ctx context.Context, owner UseOwner, id frame.InstallationID) ([]frame.ReleaseRef, error) {
	values, err := owner.Held(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("host: read the releases that %s holds: %w", owner.ID, err)
	}
	dependencies := make([]frame.ReleaseRef, 0, len(values))
	for _, release := range values {
		if err := release.Validate(); err != nil {
			return nil, fmt.Errorf("%w: a release that %s holds: %w", frame.ErrInvalid, owner.ID, err)
		}
		dependencies = append(dependencies, frame.ReleaseRef{InstallationID: id, Release: release})
	}
	return frame.CompactReleases(dependencies), nil
}

func onlyRequestCancellation(ctx context.Context, err error) bool {
	if ctx.Err() == nil || err == nil {
		return false
	}
	switch value := err.(type) {
	case interface{ Unwrap() []error }:
		causes := value.Unwrap()
		return len(causes) > 0 && !slices.ContainsFunc(causes, func(cause error) bool { return !onlyRequestCancellation(ctx, cause) })
	case interface{ Unwrap() error }:
		return onlyRequestCancellation(ctx, value.Unwrap())
	default:
		return errors.Is(ctx.Err(), err) || errors.Is(context.Cause(ctx), err)
	}
}

// CheckUnused refuses while a business owner holds a release of the
// installation. RegisterUseOwner fails after the first check. A failed read
// requires recovery.
func (a *admissionState) CheckUnused(ctx context.Context, id frame.InstallationID) error {
	if err := frame.ContextError(ctx); err != nil {
		return err
	}
	if err := id.Validate(); err != nil {
		return err
	}
	a.mu.Lock()
	a.ownersSealed = true
	owners := a.owners
	a.mu.Unlock()
	var retained []RetainedDependency
	var err error
	a.conclude("the read of held releases", func() { retained, err = readRetained(ctx, owners, id) })
	if err != nil {
		if onlyRequestCancellation(ctx, err) {
			return err
		}
		return a.recoveryFailure(err)
	}
	if len(retained) != 0 {
		return &RetainedDependencyConflict{retention: retained[0]}
	}
	return nil
}

func (a Admission) Valid() bool { return a.admissionState != nil }

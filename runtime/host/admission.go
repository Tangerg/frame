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

// UseOwner binds an identity to a reader of the original business records.
// Held must read the current committed releases for the queried installation.
// Registration copies the binding. The reader must keep the same authority
// for its lifetime, even as its business records change.
type UseOwner struct {
	ID   string
	Held func(context.Context, frame.InstallationID) ([]framevalue.Digest, error)
}

// RetainedDependency identifies the original business owner that still requires
// an exact release. It is a fresh read projection, not another retention record.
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

// Admission serializes new uses with changes and bounded storage commits. Its
// state mutex is never held during storage, execution or consumer code.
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

// Reports are immutable recovery identities. Additional reports retain the
// original cause, so old observations cannot retain later error graphs.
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
	mutationAdmission    admissionKind = "shared"
	maintenanceAdmission admissionKind = "maintenance"
)

// The proof expires with its original gate interval. Maintenance must not
// authorize new mutations while recovery has sealed normal admission.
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

// NewAdmissionWithLimits bounds scope and business-owner records. A fenced
// scope retains its generation and still occupies capacity.
func NewAdmissionWithLimits(limits AdmissionLimits) (Admission, error) {
	var err error
	if limits.MaxScopes, err = frame.ResolveLimit("scopes", limits.MaxScopes, defaultMaxScopes); err != nil {
		return Admission{}, err
	}
	if limits.MaxUseOwners, err = frame.ResolveLimit("use owners", limits.MaxUseOwners, defaultMaxUseOwners); err != nil {
		return Admission{}, err
	}
	return Admission{&admissionState{
		slot:   make(chan struct{}, 1),
		limits: limits,
		scopes: make(map[scopeKey]*scopeState),
	}}, nil
}

// acquire takes the single admission slot; the caller must call the returned
// release exactly once.
func (a *admissionState) acquire(ctx context.Context) (func(), error) {
	if a == nil {
		return nil, frame.ErrInvalid
	}
	if err := frame.ContextError(ctx); err != nil {
		return nil, err
	}
	select {
	case a.slot <- struct{}{}:
	case <-ctx.Done():
		return nil, frame.ContextError(ctx)
	}
	release := func() { <-a.slot }
	if err := frame.ContextError(ctx); err != nil {
		release()
		return nil, err
	}
	return release, nil
}

// Admit supplies proof of this exact bounded admission to trusted storage and
// binding validation. Its callback must not reenter the gate or invoke a plugin.
// A retained context stops authorizing work when the callback returns.
func (a *admissionState) Admit(ctx context.Context, apply func(context.Context) error) error {
	return a.run(ctx, mutationAdmission, apply)
}

// Maintenance uses the same gate while recovery is required. Its caller may
// only settle original operations, seal authority or release existing resources.
func (a *admissionState) Maintenance(ctx context.Context, apply func(context.Context) error) error {
	return a.run(ctx, maintenanceAdmission, apply)
}

func (a *admissionState) run(ctx context.Context, kind admissionKind, apply func(context.Context) error) error {
	if apply == nil {
		return frame.ErrInvalid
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
		return fmt.Errorf("%w: active %s admission is required", frame.ErrInvalid, kind)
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
	// Publish the fence before running caller code. Every snapshot shares
	// the first cause's immutable diagnostic, even as the count advances.
	a.recovery = &recoveryReport{cause: cause, detail: sync.OnceValue(func() string { return frame.Diagnostic(cause) })}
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

// Recover supplies maintenance admission while restore checks the original
// evidence. It only clears the barrier it observed before calling restore.
func (a *admissionState) Recover(ctx context.Context, restore func(context.Context) error) error {
	if restore == nil {
		return frame.ErrInvalid
	}
	return a.Maintenance(ctx, func(ctx context.Context) error {
		a.mu.Lock()
		observed := a.recovery
		a.mu.Unlock()
		returned := false
		defer func() {
			if !returned {
				a.RequireRecovery(fmt.Errorf("%w: restoration interrupted", ErrRecoveryRequired))
			}
		}()
		err := restore(ctx)
		returned = true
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
		if !frame.ValidName(owner.ID) || owner.Held == nil {
			return frame.ErrInvalid
		}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.ownersSealed {
		return fmt.Errorf("%w: business owners already sealed", frame.ErrClosed)
	}
	if len(owners) > a.limits.MaxUseOwners-len(a.owners) {
		return fmt.Errorf("%w: use owners", frame.ErrCapacity)
	}
	// A storage read can still be traversing the previous registration.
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

// Retained observes the current business records even during recovery. Only
// the destructive decision that relies on absence may turn a read failure
// into a recovery barrier.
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
		return nil, fmt.Errorf("host: read retained dependencies from %s: %w", owner.ID, err)
	}
	dependencies := make([]frame.ReleaseRef, 0, len(values))
	for _, release := range values {
		if err := release.Validate(); err != nil {
			return nil, fmt.Errorf("%w: retained release from %s: %w", frame.ErrInvalid, owner.ID, err)
		}
		dependencies = append(dependencies, frame.ReleaseRef{InstallationID: id, Release: release})
	}
	return frame.CompactReleases(dependencies), nil
}

func (a *admissionState) untrusted(failure error) error {
	a.RequireRecovery(failure)
	return errors.Join(ErrRecoveryRequired, failure)
}

// Cancellation can accompany a real storage failure. Only an error composed
// entirely of this request's cancellation is safe to leave outside recovery.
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

// Destructive decisions rely on the complete owner set. Once one can observe
// absence, a late owner cannot introduce references to an already removed release.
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
	returned := false
	defer func() {
		if !returned {
			a.RequireRecovery(fmt.Errorf("host: retained dependency check for %s interrupted", id))
		}
	}()
	retained, err := readRetained(ctx, owners, id)
	returned = true
	if err != nil {
		if onlyRequestCancellation(ctx, err) {
			return err
		}
		return a.untrusted(err)
	}
	if len(retained) != 0 {
		return &RetainedDependencyConflict{retention: retained[0]}
	}
	return nil
}

func (a Admission) Valid() bool { return a.admissionState != nil }

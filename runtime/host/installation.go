package host

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
)

// InstallationRecord is the durable projection of one installation. The
// release digest names its declarations; their single owner is the Plugin
// supplied again when the Host restores from its original authority.
type InstallationRecord struct {
	ID            frame.InstallationID `json:"id"`
	Release       framevalue.Digest    `json:"release"`
	Configuration []byte               `json:"configuration"`
	Enabled       bool                 `json:"enabled"`
}

func (r InstallationRecord) Clone() InstallationRecord {
	r.Configuration = bytes.Clone(r.Configuration)
	return r
}

func (r InstallationRecord) Unit(id frame.UnitID) frame.UnitRef {
	return frame.UnitRef{InstallationID: r.ID, Release: r.Release, UnitID: id}
}

func (r InstallationRecord) equal(other InstallationRecord) bool {
	return r.ID == other.ID && r.Release == other.Release && r.Enabled == other.Enabled &&
		bytes.Equal(r.Configuration, other.Configuration)
}

// InstallationChange is one admitted transition; a nil side is absence.
// Intent is the caller's value for this transition, handed unchanged to the
// store so an owner can commit its own writes in the same transaction.
type InstallationChange struct {
	Before *InstallationRecord
	After  *InstallationRecord
	Intent any
}

// InstallationStore only encodes a transition already admitted by Host. A
// domain-specific use owner retains its own business rows and binding snapshots.
type InstallationStore interface {
	CommitInstallation(context.Context, InstallationChange) (CommitState, error)
	// Installations reads the current committed records inside Host maintenance.
	// It must not reenter the shared admission gate.
	Installations(context.Context) ([]InstallationRecord, error)
}

type InstallationConfig struct {
	ID            frame.InstallationID
	Plugin        *frame.Plugin
	Configuration []byte
	Enabled       bool
	Intent        any
}

func (c InstallationConfig) capture() (*installed, error) {
	if err := c.ID.Validate(); err != nil {
		return nil, err
	}
	if c.Plugin == nil {
		return nil, frame.ErrInvalid
	}
	plugin := *c.Plugin
	if err := plugin.Revision().Validate(); err != nil {
		return nil, err
	}
	return newInstalled(InstallationRecord{ID: c.ID, Release: plugin.Revision(), Configuration: bytes.Clone(c.Configuration), Enabled: c.Enabled}, plugin), nil
}

// The captured plugin has no external mutable handle. Its record is a durable
// projection, and its scope fences everything started under this installation.
// The configuration digest is the bound-unit identity of the immutable record.
type installed struct {
	record        InstallationRecord
	configuration framevalue.Digest
	plugin        frame.Plugin
	units         []frame.Unit
	byID          map[frame.UnitID]*frame.Unit
	scope         ScopeGrant
}

func newInstalled(record InstallationRecord, plugin frame.Plugin) *installed {
	// Planning revisits units along each dependency edge. Index the captured
	// release once and retain declaration order for admission diagnostics.
	units := plugin.Units()
	byID := make(map[frame.UnitID]*frame.Unit, len(units))
	for i := range units {
		byID[units[i].Declaration.ID] = &units[i]
	}
	return &installed{record: record, configuration: framevalue.Hash(record.Configuration), plugin: plugin, units: units, byID: byID}
}

// withEnabled proposes the same release and configuration with another
// enabled state; the scope follows only after the transition commits.
func (i *installed) withEnabled(enabled bool) *installed {
	next := *i
	next.record.Enabled = enabled
	next.scope = ScopeGrant{}
	return &next
}

// InstallationFailure carries the original commit conclusion even if local
// reconciliation later fails.
type InstallationFailure struct {
	ID    frame.InstallationID
	State CommitState
	Cause error
}

func (e *InstallationFailure) Error() string {
	return "host: installation " + e.ID.String() + " (" + string(e.State) + "): " + e.Cause.Error()
}
func (e *InstallationFailure) Unwrap() error { return e.Cause }

func installationFailure(id frame.InstallationID, state CommitState, cause error) error {
	if cause == nil {
		return nil
	}
	return &InstallationFailure{ID: id, State: state, Cause: cause}
}

// InstallationConclusion applies to Host installation operations. A preflight
// rejection never reached storage.
func InstallationConclusion(err error) CommitState {
	if err == nil {
		return Committed
	}
	if failure, ok := errors.AsType[*InstallationFailure](err); ok {
		return failure.State
	}
	return NotCommitted
}

func (h *hostState) Installation(id frame.InstallationID) (InstallationRecord, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	entry := h.installations.records[id]
	if entry == nil {
		return InstallationRecord{}, false
	}
	return entry.record.Clone(), true
}

func (h *hostState) Install(ctx context.Context, config InstallationConfig) (InstallationRecord, error) {
	entry, err := config.capture()
	if err != nil {
		return InstallationRecord{}, err
	}
	state, _, err := h.mutateInstallation(ctx, entry.record.ID, config.Intent, func(current *installed) (*installed, error) {
		if current != nil {
			return nil, fmt.Errorf("%w: installation already exists", frame.ErrInvalid)
		}
		return entry, nil
	})
	if state != Committed {
		return InstallationRecord{}, installationFailure(config.ID, state, err)
	}
	return entry.record.Clone(), installationFailure(config.ID, state, err)
}

// projectInstallationScope grants a newly committed enabled installation. The
// commit is already a fact, so a local failure requires recovery.
func (h *hostState) projectInstallationScope(transition *installationTransition, commitErr error) error {
	entry := transition.after
	key := installationScope(transition.id())
	if entry == nil || !entry.record.Enabled {
		h.admission.fenceScope(key)
		return nil
	}
	grant, err := h.admission.restoreScope(key, transition.admittedScope)
	if err != nil {
		h.admission.RequireRecovery(err)
		return errors.Join(ErrRecoveryRequired, commitErr, err)
	}
	entry.scope = grant
	return nil
}

// Update checks the expected record under the same admission as retention and
// commit. The returned IDs name the original instances affected by that
// transition, including consumers on other installations. A no-op or a refusal
// has no affected instances. A committed update may return IDs with an error.
func (h *hostState) Update(ctx context.Context, expected InstallationRecord, config InstallationConfig) (retiring []string, err error) {
	next, err := config.capture()
	if err != nil {
		return nil, err
	}
	if next.record.ID != expected.ID {
		return nil, frame.ErrInvalid
	}
	return h.changeInstallation(ctx, next.record.ID, config.Intent, func(current *installed) (*installed, error) {
		if !current.record.equal(expected) {
			return nil, ErrStaleBinding
		}
		return next, nil
	})
}

// Enable grants a fresh installation scope generation to the existing record.
func (h *hostState) Enable(ctx context.Context, id frame.InstallationID, intent any) error {
	_, err := h.changeInstallation(ctx, id, intent, func(current *installed) (*installed, error) {
		return current.withEnabled(true), nil
	})
	return err
}

// Disable fences the installation scope and retires every current instance.
func (h *hostState) Disable(ctx context.Context, id frame.InstallationID, intent any) error {
	_, err := h.changeInstallation(ctx, id, intent, func(current *installed) (*installed, error) {
		return current.withEnabled(false), nil
	})
	return err
}

func (h *hostState) Replace(ctx context.Context, id frame.InstallationID, plugin *frame.Plugin, configuration []byte, intent any) error {
	next, err := (InstallationConfig{ID: id, Plugin: plugin, Configuration: configuration}).capture()
	if err != nil {
		return err
	}
	_, err = h.changeInstallation(ctx, id, intent, func(current *installed) (*installed, error) {
		next.record.Enabled = current.record.Enabled
		return next, nil
	})
	return err
}

func (h *hostState) Uninstall(ctx context.Context, id frame.InstallationID, intent any) error {
	_, err := h.changeInstallation(ctx, id, intent, func(*installed) (*installed, error) { return nil, nil })
	return err
}

// An admitted transition retains its exact intent and scope revision until the
// durable outcome has been projected. Recovery cannot infer this intent from
// Enabled alone or reopen a generation fenced after the original admission.
type installationTransition struct {
	before        *installed
	after         *installed
	intent        any
	admittedScope *scopeState
}

func (t *installationTransition) id() frame.InstallationID {
	if t.after != nil {
		return t.after.record.ID
	}
	return t.before.record.ID
}

// destructive transitions invalidate every binding to the original release or
// configuration, so they require that no business owner still retains it.
func (t *installationTransition) destructive() bool {
	return t.before != nil && (t.after == nil || t.after.record.Release != t.before.record.Release || !bytes.Equal(t.after.record.Configuration, t.before.record.Configuration))
}

func (t *installationTransition) change() InstallationChange {
	change := InstallationChange{Intent: t.intent}
	if t.before != nil {
		before := t.before.record.Clone()
		change.Before = &before
	}
	if t.after != nil {
		after := t.after.record.Clone()
		change.After = &after
	}
	return change
}

func (h *hostState) changeInstallation(ctx context.Context, id frame.InstallationID, intent any, prepare func(*installed) (*installed, error)) ([]string, error) {
	state, retiring, err := h.mutateInstallation(ctx, id, intent, func(current *installed) (*installed, error) {
		if current == nil {
			return nil, ErrUnavailable
		}
		return prepare(current)
	})
	return retiring, installationFailure(id, state, err)
}

func (h *hostState) mutateInstallation(ctx context.Context, id frame.InstallationID, intent any, prepare func(*installed) (*installed, error)) (CommitState, []string, error) {
	if err := id.Validate(); err != nil {
		return NotCommitted, nil, err
	}
	state := NotCommitted
	var retiring []string
	err := h.admitInstallation(ctx, func(admitted context.Context) error {
		transition, err := h.planInstallationTransition(id, prepare)
		if err != nil {
			return err
		}
		if transition == nil {
			state = Committed
			return nil
		}
		transition.intent = intent
		next := transition.after
		if next != nil && next.record.Enabled {
			if err := h.admission.checkScopeCapacity(installationScope(id)); err != nil {
				return err
			}
		}
		if transition.destructive() {
			if err := h.admission.CheckUnused(admitted, id); err != nil {
				return err
			}
		}
		var commitErr error
		state, commitErr = h.commitInstallation(admitted, transition)
		if state != Committed {
			return commitErr
		}
		if err := h.projectInstallationScope(transition, commitErr); err != nil {
			return err
		}
		retiring = h.applyInstallationTransition(transition)
		return commitErr
	})
	return state, retiring, err
}

func (h *hostState) planInstallationTransition(id frame.InstallationID, prepare func(*installed) (*installed, error)) (*installationTransition, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.lifetime.IsClosing() {
		return nil, frame.ErrClosed
	}
	current := h.installations.records[id]
	next, err := prepare(current)
	if err != nil {
		return nil, err
	}
	changesDefinition := next != nil && (current == nil || next.plugin != current.plugin)
	if changesDefinition {
		if err := h.checkReleaseLocked(next.plugin); err != nil {
			return nil, err
		}
	}
	if current != nil && next != nil && current.record.equal(next.record) {
		return nil, nil
	}
	if current == nil && len(h.installations.records) >= h.limits.MaxInstallations {
		return nil, fmt.Errorf("%w: installations", frame.ErrCapacity)
	}
	transition := &installationTransition{before: current, after: next}
	if transition.destructive() {
		if conflict := h.uses.conflict(id); conflict != nil {
			return nil, conflict
		}
	}
	if changesDefinition {
		if err := h.validateUnitsLocked(next.units); err != nil {
			return nil, err
		}
	}
	return transition, nil
}

func (h *hostState) applyInstallationTransition(transition *installationTransition) []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	id := transition.id()
	h.installations.replace(id, transition.after)
	h.installationTransition = nil
	var retiring []string
	for instance := range h.resident.byInstallation[id] {
		instance.withdrawLocked()
		retiring = append(retiring, instance.id)
	}
	slices.Sort(retiring)
	return retiring
}

// The close outcome must include control transactions already admitted, even
// if they have yet to create a resource or to publish their local projection.
func (h *hostState) admitInstallation(ctx context.Context, apply func(context.Context) error) error {
	return h.admission.Admit(ctx, func(admitted context.Context) error {
		h.mu.Lock()
		pending := h.installationTransition != nil
		h.mu.Unlock()
		if pending {
			err := fmt.Errorf("%w: original installation transition requires restoration", ErrRecoveryRequired)
			h.admission.RequireRecovery(err)
			return err
		}
		work, err := h.lifetime.Enter(admitted)
		if err != nil {
			return err
		}
		defer work.Finish()
		return apply(admitted)
	})
}

func (h *hostState) commitInstallation(ctx context.Context, transition *installationTransition) (CommitState, error) {
	if err := h.admission.CheckAdmitted(ctx); err != nil {
		return NotCommitted, err
	}
	if err := h.admission.RecoveryError(); err != nil {
		return NotCommitted, err
	}
	transition.admittedScope = h.admission.captureScope(installationScope(transition.id()))
	h.mu.Lock()
	h.installationTransition = transition
	h.mu.Unlock()
	if h.durable == nil {
		return Committed, nil
	}
	returned := false
	defer func() {
		if !returned {
			h.admission.RequireRecovery(fmt.Errorf("%w: installation commit interrupted", ErrRecoveryRequired))
		}
	}()
	state, err := h.durable.CommitInstallation(ctx, transition.change())
	returned = true
	switch state {
	case Committed:
		return Committed, err
	case NotCommitted:
		h.mu.Lock()
		h.installationTransition = nil
		h.mu.Unlock()
		if err == nil {
			err = fmt.Errorf("%w: installation commit rejected", ErrUnavailable)
		}
		return NotCommitted, err
	default:
		h.admission.RequireRecovery(errors.Join(ErrRecoveryRequired, err))
		return CommitIndeterminate, errors.Join(ErrRecoveryRequired, err)
	}
}

func (h *hostState) checkReleaseLocked(plugin frame.Plugin) error {
	for _, original := range h.installations.records {
		if original.plugin.Revision() == plugin.Revision() && !original.plugin.MatchesDefinition(plugin) {
			return fmt.Errorf("%w: release definition changed", frame.ErrContractMismatch)
		}
	}
	for _, original := range h.resident.byID {
		if original.plugin.Revision() != plugin.Revision() || original.plugin.MatchesDefinition(plugin) {
			continue
		}
		if outcome, _ := original.lifetime.CloseOutcome(); !outcome.Released {
			return fmt.Errorf("%w: release definition changed while the original instance is still resident", frame.ErrContractMismatch)
		}
	}
	return nil
}

func (h *hostState) validateUnitsLocked(units []frame.Unit) error {
	for _, declared := range units {
		unit := declared.Declaration
		if unit.Profile != frame.NativeGo && h.drivers[unit.Profile].Driver == nil {
			return fmt.Errorf("%w: execution profile %s", ErrUnavailable, unit.Profile)
		}
		for _, export := range unit.Exports {
			if h.contracts.lookup(export.Contract) == nil {
				return fmt.Errorf("%w: export contract %s not registered", frame.ErrContractMismatch, export.Contract)
			}
		}
		for _, required := range unit.Imports {
			if h.contracts.lookup(required.Contract) == nil {
				return fmt.Errorf("%w: import contract %s not registered", frame.ErrContractMismatch, required.Contract)
			}
		}
	}
	return nil
}

func (t *installationTransition) acceptsRestoration(restored *installed) bool {
	for _, expected := range []*installed{t.before, t.after} {
		if restored == nil && expected == nil {
			return true
		}
		if restored != nil && expected != nil && restored.record.equal(expected.record) {
			return restored.plugin.MatchesDefinition(expected.plugin)
		}
	}
	return false
}

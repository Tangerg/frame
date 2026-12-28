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

// InstallationRecord is one stored installation. It does not contain the
// plugin: Restore needs the plugin that Release names.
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

// InstallationChange is one admitted transition; a nil side is absence. Intent
// is the caller's own value, so the store can commit the caller's writes in the
// same transaction.
type InstallationChange struct {
	Before *InstallationRecord
	After  *InstallationRecord
	Intent any
}

// InstallationStore persists the transitions that a Host admitted. The Host
// calls it during an admission, so it must not call the Admission itself.
type InstallationStore interface {
	CommitInstallation(context.Context, InstallationChange) (CommitState, error)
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
		return nil, fmt.Errorf("%w: InstallationConfig.Plugin is nil", frame.ErrInvalid)
	}
	plugin := *c.Plugin
	if err := plugin.Revision().Validate(); err != nil {
		return nil, err
	}
	return newInstalled(InstallationRecord{ID: c.ID, Release: plugin.Revision(), Configuration: bytes.Clone(c.Configuration), Enabled: c.Enabled}, plugin), nil
}

type installed struct {
	record        InstallationRecord
	configuration framevalue.Digest
	plugin        frame.Plugin
	units         []frame.Unit
	byID          map[frame.UnitID]*frame.Unit
	scope         ScopeGrant
}

func newInstalled(record InstallationRecord, plugin frame.Plugin) *installed {
	units := plugin.Units()
	byID := make(map[frame.UnitID]*frame.Unit, len(units))
	for i := range units {
		byID[units[i].Declaration.ID] = &units[i]
	}
	return &installed{record: record, configuration: framevalue.Hash(record.Configuration), plugin: plugin, units: units, byID: byID}
}

func (i *installed) withEnabled(enabled bool) *installed {
	next := *i
	next.record.Enabled = enabled
	next.scope = ScopeGrant{}
	return &next
}

// InstallationFailure says how far a failed change got. State is Committed when
// only a later step failed.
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

// InstallationConclusion says whether the installation change that returned err
// was committed.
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
			return nil, fmt.Errorf("%w: the installation already exists", frame.ErrInvalid)
		}
		return entry, nil
	})
	if state != Committed {
		return InstallationRecord{}, installationFailure(config.ID, state, err)
	}
	return entry.record.Clone(), installationFailure(config.ID, state, err)
}

func (h *hostState) projectInstallationScope(transition *installationTransition, commitErr error) error {
	entry := transition.after
	key := installationScope(transition.id())
	if entry == nil || !entry.record.Enabled {
		h.admission.fenceScope(key)
		return nil
	}
	grant, err := h.admission.restoreScope(key, transition.admittedScope)
	if err != nil {
		return errors.Join(h.admission.recoveryFailure(err), commitErr)
	}
	entry.scope = grant
	return nil
}

// Update changes the installation only while it still equals expected. It
// returns the instances that retire because of the change, including consumers
// in other installations, even when a committed update also returns an error.
func (h *hostState) Update(ctx context.Context, expected InstallationRecord, config InstallationConfig) (retiring []string, err error) {
	next, err := config.capture()
	if err != nil {
		return nil, err
	}
	if next.record.ID != expected.ID {
		return nil, fmt.Errorf("%w: the configuration is for the installation %s, not for %s", frame.ErrInvalid, next.record.ID, expected.ID)
	}
	return h.changeInstallation(ctx, next.record.ID, config.Intent, func(current *installed) (*installed, error) {
		if !current.record.equal(expected) {
			return nil, fmt.Errorf("%w: the installation %s has changed; read it again", ErrStaleBinding, expected.ID)
		}
		return next, nil
	})
}

// Enable lets new plans use the installation. The store gets intent in the
// InstallationChange.
func (h *hostState) Enable(ctx context.Context, id frame.InstallationID, intent any) error {
	_, err := h.changeInstallation(ctx, id, intent, func(current *installed) (*installed, error) {
		return current.withEnabled(true), nil
	})
	return err
}

// Disable also retires every instance of the installation. The store gets
// intent in the InstallationChange.
func (h *hostState) Disable(ctx context.Context, id frame.InstallationID, intent any) error {
	_, err := h.changeInstallation(ctx, id, intent, func(current *installed) (*installed, error) {
		return current.withEnabled(false), nil
	})
	return err
}

// Replace changes the release and the configuration, but not whether the
// installation is enabled. It fails with ErrInUse while the installation is in
// use. The store gets intent in the InstallationChange.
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

// Uninstall fails with ErrInUse while the installation is in use. The store gets
// intent in the InstallationChange.
func (h *hostState) Uninstall(ctx context.Context, id frame.InstallationID, intent any) error {
	_, err := h.changeInstallation(ctx, id, intent, func(*installed) (*installed, error) { return nil, nil })
	return err
}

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
			return nil, fmt.Errorf("%w: the installation does not exist", ErrUnavailable)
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
		return nil, errHostClosed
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
		return nil, fmt.Errorf("%w: MaxInstallations is %d", frame.ErrCapacity, h.limits.MaxInstallations)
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

func (h *hostState) admitInstallation(ctx context.Context, apply func(context.Context) error) error {
	return h.admission.Admit(ctx, func(admitted context.Context) error {
		h.mu.Lock()
		pending := h.installationTransition != nil
		h.mu.Unlock()
		if pending {
			return h.admission.recoveryFailure(errors.New("host: the last installation change has no known result; call Restore"))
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
	state, err := h.admission.commit("the installation change", func() (CommitState, error) {
		return h.durable.CommitInstallation(ctx, transition.change())
	})
	if state == NotCommitted {
		h.mu.Lock()
		h.installationTransition = nil
		h.mu.Unlock()
	}
	return state, err
}

func (h *hostState) checkReleaseLocked(plugin frame.Plugin) error {
	for id, existing := range h.installations.records {
		if existing.plugin.Revision() == plugin.Revision() && !existing.plugin.MatchesDefinition(plugin) {
			return fmt.Errorf("%w: installation %s defines release %s differently", frame.ErrContractMismatch, id, plugin.Revision())
		}
	}
	for _, resident := range h.resident.byID {
		if resident.plugin.Revision() != plugin.Revision() || resident.plugin.MatchesDefinition(plugin) {
			continue
		}
		if outcome, _ := resident.lifetime.CloseOutcome(); !outcome.Released {
			return fmt.Errorf("%w: unit %s still runs another definition of release %s", frame.ErrContractMismatch, resident.binding.Source, plugin.Revision())
		}
	}
	return nil
}

func (h *hostState) validateUnitsLocked(units []frame.Unit) error {
	for _, declared := range units {
		unit := declared.Declaration
		if unit.Profile != frame.NativeGo && h.drivers[unit.Profile].Driver == nil {
			return fmt.Errorf("%w: no driver for profile %s", ErrUnavailable, unit.Profile)
		}
		for _, export := range unit.Exports {
			if h.contracts.lookup(export.Contract) == nil {
				return fmt.Errorf("%w: the contract %s of export %s is not registered", frame.ErrContractMismatch, export.Contract, export.Name)
			}
		}
		for _, required := range unit.Imports {
			if h.contracts.lookup(required.Contract) == nil {
				return fmt.Errorf("%w: the contract %s of import %s is not registered", frame.ErrContractMismatch, required.Contract, required.Slot)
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

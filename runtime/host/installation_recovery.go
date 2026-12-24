package host

import (
	"context"
	"fmt"

	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
)

// Restore reads the stored installations again. plugins must supply every
// release that they name. Recovery stays required: the application ends it
// after it has restored its other owners.
func (h *hostState) Restore(ctx context.Context, plugins []*frame.Plugin) error {
	if h.durable == nil {
		return fmt.Errorf("%w: only a host with a durable authority can restore installations", frame.ErrInvalid)
	}
	definitions := make(map[framevalue.Digest]frame.Plugin, len(plugins))
	for _, plugin := range plugins {
		if plugin == nil {
			return fmt.Errorf("%w: a plugin is nil", frame.ErrInvalid)
		}
		captured := *plugin
		if err := captured.Revision().Validate(); err != nil {
			return err
		}
		if existing, found := definitions[captured.Revision()]; found && !existing.MatchesDefinition(captured) {
			return fmt.Errorf("%w: two plugins define release %s differently", frame.ErrContractMismatch, captured.Revision())
		}
		definitions[captured.Revision()] = captured
	}
	return h.admission.Maintenance(ctx, func(admitted context.Context) error {
		return h.restoreUnderMaintenance(admitted, definitions)
	})
}

func (h *hostState) restoreUnderMaintenance(ctx context.Context, definitions map[framevalue.Digest]frame.Plugin) error {
	work, err := h.lifetime.Enter(ctx)
	if err != nil {
		return err
	}
	defer work.Finish()
	h.mu.Lock()
	err = h.checkRestorationLocked()
	h.mu.Unlock()
	if err != nil {
		return err
	}
	records, err := h.readInstallationRestoration(work.Context())
	if err != nil {
		return err
	}
	return h.projectInstallationRestoration(work.Context(), records, definitions)
}

func (h *hostState) checkRestorationLocked() error {
	if h.lifetime.IsClosing() {
		return errHostClosed
	}
	if len(h.resident.byID) != 0 || len(h.uses.byID) != 0 {
		return fmt.Errorf("%w: %d instances and %d Uses", ErrInUse, len(h.resident.byID), len(h.uses.byID))
	}
	return nil
}

func (h *hostState) readInstallationRestoration(ctx context.Context) ([]InstallationRecord, error) {
	var records []InstallationRecord
	var err error
	h.admission.conclude("the read of stored installations", func() { records, err = h.durable.Installations(ctx) })
	if err == nil {
		return records, nil
	}
	failure := fmt.Errorf("host: read the stored installations: %w", err)
	if onlyRequestCancellation(ctx, err) {
		return nil, failure
	}
	return nil, h.admission.recoveryFailure(failure)
}

func (h *hostState) projectInstallationRestoration(ctx context.Context, records []InstallationRecord, definitions map[framevalue.Digest]frame.Plugin) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := frame.ContextError(ctx); err != nil {
		return err
	}
	if err := h.checkRestorationLocked(); err != nil {
		return err
	}
	restored, err := h.restoredInstallationsLocked(records, definitions)
	if err != nil {
		return err
	}
	transition := h.installationTransition
	if transition != nil && !transition.acceptsRestoration(restored.records[transition.id()]) {
		return fmt.Errorf("%w: the stored installation %s is neither the old nor the new state of its interrupted change", ErrStaleBinding, transition.id())
	}
	for _, entry := range restored.records {
		if !entry.record.Enabled {
			continue
		}
		var admittedScope *scopeState
		if transition != nil && transition.after != nil && transition.after.record.equal(entry.record) {
			admittedScope = transition.admittedScope
		}
		if entry.scope, err = h.admission.restoreScope(installationScope(entry.record.ID), admittedScope); err != nil {
			return err
		}
	}
	for id := range h.installations.records {
		if entry := restored.records[id]; entry == nil || !entry.record.Enabled {
			h.admission.fenceScope(installationScope(id))
		}
	}
	h.installations = restored
	h.installationTransition = nil
	return nil
}

func (h *hostState) restoredInstallationsLocked(records []InstallationRecord, definitions map[framevalue.Digest]frame.Plugin) (installationSet, error) {
	if len(records) > h.limits.MaxInstallations {
		return installationSet{}, fmt.Errorf("%w: %d stored installations; MaxInstallations is %d", frame.ErrCapacity, len(records), h.limits.MaxInstallations)
	}
	restored := newInstallationSet(len(records))
	var scopes []scopeKey
	for _, record := range records {
		if err := record.ID.Validate(); err != nil {
			return installationSet{}, err
		}
		plugin, found := definitions[record.Release]
		if !found {
			return installationSet{}, fmt.Errorf("%w: no plugin was given for release %s of installation %s", ErrUnavailable, record.Release, record.ID)
		}
		if err := h.checkReleaseLocked(plugin); err != nil {
			return installationSet{}, err
		}
		if restored.records[record.ID] != nil {
			return installationSet{}, fmt.Errorf("%w: the authority has two records of the installation %s", frame.ErrInvalid, record.ID)
		}
		installation := newInstalled(record.Clone(), plugin)
		if err := h.validateUnitsLocked(installation.units); err != nil {
			return installationSet{}, err
		}
		restored.replace(record.ID, installation)
		if record.Enabled {
			scopes = append(scopes, installationScope(record.ID))
		}
	}
	return restored, h.admission.checkScopeCapacity(scopes...)
}

package host

import (
	"context"
	"errors"
	"fmt"

	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
)

// Restore reads and projects the original durable authority under one maintenance
// admission that also confirms the projection. Caller-held records
// cannot authorize restoration. Retained business dependencies and execution
// protection must also be restored before the caller clears recovery; this
// operation neither starts resources nor clears that fence.
func (h *hostState) Restore(ctx context.Context, plugins []*Plugin) error {
	if h.durable == nil {
		return fmt.Errorf("%w: installation restoration requires durable authority", frame.ErrInvalid)
	}
	definitions := make(map[framevalue.Digest]Plugin, len(plugins))
	for _, plugin := range plugins {
		if plugin == nil {
			return frame.ErrInvalid
		}
		captured := *plugin
		if err := captured.Revision().Validate(); err != nil {
			return err
		}
		if existing, found := definitions[captured.revision]; found && !existing.matchesDefinition(captured) {
			return frame.ErrContractMismatch
		}
		definitions[captured.revision] = captured
	}
	return h.admission.Maintenance(ctx, func(admitted context.Context) error {
		return h.restoreUnderMaintenance(admitted, definitions)
	})
}

func (h *hostState) restoreUnderMaintenance(ctx context.Context, definitions map[framevalue.Digest]Plugin) error {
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
	if err := h.projectInstallationRestoration(work.Context(), records, definitions); err != nil {
		return err
	}
	failure := fmt.Errorf("%w: installation restoration confirmation interrupted", ErrRecoveryRequired)
	defer func() {
		if failure != nil {
			h.admission.RequireRecovery(failure)
		}
	}()
	failure = h.durable.ConfirmRestoredInstallations(ctx)
	if failure != nil {
		return errors.Join(ErrRecoveryRequired, failure)
	}
	return nil
}

func (h *hostState) checkRestorationLocked() error {
	if h.lifetime.IsClosing() {
		return frame.ErrClosed
	}
	if len(h.resident.byID) != 0 || len(h.uses.byID) != 0 {
		return ErrInUse
	}
	return nil
}

func (h *hostState) readInstallationRestoration(ctx context.Context) ([]InstallationRecord, error) {
	returned := false
	defer func() {
		if !returned {
			h.admission.RequireRecovery(fmt.Errorf("%w: installation restoration read interrupted", ErrRecoveryRequired))
		}
	}()
	records, err := h.durable.Installations(ctx)
	returned = true
	if err == nil {
		return records, nil
	}
	failure := fmt.Errorf("host: read installation restoration: %w", err)
	if onlyRequestCancellation(ctx, err) {
		return nil, failure
	}
	return nil, h.admission.untrusted(failure)
}

func (h *hostState) projectInstallationRestoration(ctx context.Context, records []InstallationRecord, definitions map[framevalue.Digest]Plugin) error {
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
		return ErrStaleBinding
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

func (h *hostState) restoredInstallationsLocked(records []InstallationRecord, definitions map[framevalue.Digest]Plugin) (installationSet, error) {
	if len(records) > h.limits.MaxInstallations {
		return installationSet{}, fmt.Errorf("%w: installations", frame.ErrCapacity)
	}
	restored := newInstallationSet(len(records))
	var scopes []scopeKey
	for _, record := range records {
		if err := record.ID.Validate(); err != nil {
			return installationSet{}, err
		}
		plugin, found := definitions[record.Release]
		if !found {
			return installationSet{}, fmt.Errorf("%w: definition for retained release", ErrUnavailable)
		}
		if err := h.checkReleaseLocked(plugin); err != nil {
			return installationSet{}, err
		}
		if restored.records[record.ID] != nil {
			return installationSet{}, frame.ErrInvalid
		}
		if err := h.validateUnitsLocked(plugin); err != nil {
			return installationSet{}, err
		}
		restored.replace(record.ID, newInstalled(record.Clone(), plugin))
		if record.Enabled {
			scopes = append(scopes, installationScope(record.ID))
		}
	}
	return restored, h.admission.checkScopeCapacity(scopes...)
}

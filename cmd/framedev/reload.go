package main

import (
	"context"
	"crypto/rand"
	"errors"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/Tangerg/frame"
	framehost "github.com/Tangerg/frame/host"
	"github.com/Tangerg/frame/value"
)

type reloadPhase string

const (
	building                   reloadPhase = "building"
	unchanged                  reloadPhase = "unchanged"
	draining                   reloadPhase = "draining"
	updating                   reloadPhase = "updating"
	retiring                   reloadPhase = "retiring"
	preparing                  reloadPhase = "preparing"
	callable                   reloadPhase = "callable"
	buildFailed                reloadPhase = "build_failed"
	commitFailed               reloadPhase = "commit_failed"
	commitUnknown              reloadPhase = "commit_unknown"
	commitReconciliationFailed reloadPhase = "commit_reconciliation_failed"
	retirementFailed           reloadPhase = "retirement_unconfirmed"
	preparationFailed          reloadPhase = "preparation_failed"
)

type reloadTrigger uint8

const (
	requestedReload reloadTrigger = iota
	watchedReload
)

type reloadView struct {
	ID                string                `json:"id"`
	Complete          bool                  `json:"complete"`
	Phase             reloadPhase           `json:"phase"`
	ObservedInputs    value.Digest          `json:"observedInputs"`
	Toolchain         buildToolchain        `json:"toolchain"`
	Release           value.Digest          `json:"release,omitzero"`
	ClientDigest      value.Digest          `json:"clientDigest,omitzero"`
	Commit            framehost.CommitState `json:"commit,omitempty"`
	OriginalInstances []string              `json:"originalInstances,omitempty"`
	OriginalRealm     framehost.RealmID     `json:"originalRealm,omitempty"`
	Preview           *preview              `json:"preview,omitempty"`
	Error             string                `json:"error,omitempty"`
}

type retirementView struct {
	ID                string                  `json:"id"`
	Source            framehost.UnitRef       `json:"source"`
	State             framehost.InstanceState `json:"state"`
	ConsumerInstances []string                `json:"consumerInstances,omitempty"`
	Uses              []string                `json:"uses,omitempty"`
	Close             *frame.CloseOutcome     `json:"close,omitempty"`
}

// This is one application use case, not a second Host or execution ledger.
// Observers can leave; completion still belongs to the same operation.
type reloadOperation struct {
	mu   sync.Mutex
	view reloadView
	done chan struct{}
	err  error
	emit func(event)
}

func (o *reloadOperation) report(phase reloadPhase) {
	o.mu.Lock()
	o.view.Phase = phase
	view := o.view
	o.mu.Unlock()
	o.emit(event{Kind: "operation", Operation: &view})
}

func (o *reloadOperation) snapshot() reloadView {
	o.mu.Lock()
	view := o.view
	view.Complete = o.complete()
	o.mu.Unlock()
	view.OriginalInstances = slices.Clone(view.OriginalInstances)
	if view.Complete && o.err != nil {
		view.Error = o.err.Error()
	}
	return view
}

func (o *reloadOperation) complete() bool {
	select {
	case <-o.done:
		return true
	default:
		return false
	}
}

func (o *reloadOperation) wait(ctx context.Context) (reloadView, error) {
	select {
	case <-o.done:
		return o.snapshot(), o.err
	default:
	}
	select {
	case <-o.done:
		return o.snapshot(), o.err
	case <-ctx.Done():
		select {
		case <-o.done:
			return o.snapshot(), o.err
		default:
			view := o.snapshot()
			if view.Complete {
				return view, o.err
			}
			return view, frame.ContextError(ctx)
		}
	}
}

func (d *development) reload(observed value.Digest, trigger reloadTrigger) (*reloadOperation, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closing {
		return nil, frame.ErrClosed
	}
	if d.operation != nil && !d.operation.complete() {
		return d.operation, nil
	}
	if d.operation != nil {
		if trigger == watchedReload && d.operation.view.ObservedInputs == observed {
			return nil, nil
		}
		failure := d.operation.err
		if failure != nil && framehost.InstallationConclusion(failure) != framehost.NotCommitted {
			return nil, errors.New("original installation requires authority recovery; observe the existing operation")
		}
		if errors.Is(failure, frame.ErrUnconfirmedRelease) {
			return nil, errors.New("original Realm retirement is unconfirmed; rejoin shutdown")
		}
	}
	op := &reloadOperation{view: reloadView{ID: rand.Text(), Phase: building, ObservedInputs: observed, Toolchain: d.build.toolchain}, done: make(chan struct{}), emit: d.emit}
	d.operation = op
	// Capture the original expected record before potentially slow build work.
	expected, installed := d.host.Installation(installationID)
	oldRealm := d.realm
	go func() {
		phase, err := d.performReload(op, expected, installed, oldRealm)
		op.mu.Lock()
		op.view.Phase = phase
		op.err = err
		close(op.done)
		op.mu.Unlock()
		view := op.snapshot()
		d.emit(event{Kind: "operation", Operation: &view})
	}()
	return op, nil
}

func (d *development) performReload(op *reloadOperation, expected framehost.InstallationRecord, installed bool, oldRealm *realmProcess) (_ reloadPhase, returned error) {
	op.report(building)
	next, err := d.build.build(d.owner)
	if err != nil {
		return buildFailed, err
	}
	var ownedByRealm bool
	defer func() {
		if !ownedByRealm {
			returned = errors.Join(returned, os.RemoveAll(next.directory))
		}
	}()
	release := next.artifact.Release()
	op.mu.Lock()
	op.view.Release = release
	op.view.ClientDigest = next.clientDigest
	op.mu.Unlock()
	desired := framehost.InstallationConfig{ID: installationID, Plugin: next.artifact.Plugin(), Configuration: expected.Configuration, Enabled: true}
	sameRelease := installed && expected.Release == release
	var originals []string
	op.report(updating)
	if installed {
		originals, err = d.host.Update(d.owner, expected, desired)
	} else {
		_, err = d.host.Install(d.owner, desired)
	}
	op.observeCommit(originals, err)
	if err != nil {
		return commitPhase(err), err
	}
	if sameRelease && expected.Enabled && oldRealm != nil && oldRealm.artifact.Release() == expected.Release && oldRealm.matches(next.clientDigest) {
		return unchanged, nil
	}
	var originalRealm framehost.RealmID
	var retirementDiagnostic error
	if oldRealm != nil {
		originalRealm = oldRealm.credentials.Realm.HostRealm()
		op.mu.Lock()
		op.view.OriginalRealm = originalRealm
		op.mu.Unlock()
		op.report(draining)
		released, err := oldRealm.close(d.owner)
		if !released {
			return retirementFailed, errors.Join(frame.ErrUnconfirmedRelease, err)
		}
		retirementDiagnostic = err
		d.mu.Lock()
		d.realm = nil
		d.mu.Unlock()
	}
	op.report(retiring)
	for _, original := range originals {
		if err := d.host.WaitInstanceRetired(d.owner, original); err != nil {
			return retirementFailed, errors.Join(frame.ErrUnconfirmedRelease, retirementDiagnostic, err)
		}
	}
	if originalRealm != "" {
		// A client-only edit leaves the installation untouched. After the
		// child has sealed its Realm, only already admitted instances can remain.
		for _, observation := range d.host.Observations() {
			if observation.Realm == originalRealm {
				if err := d.host.WaitInstanceRetired(d.owner, observation.ID); err != nil {
					return retirementFailed, errors.Join(frame.ErrUnconfirmedRelease, retirementDiagnostic, err)
				}
			}
		}
	}
	op.report(preparing)
	realm, err := d.openRealm(next)
	ownedByRealm = realm != nil
	if err != nil {
		return preparationFailed, errors.Join(retirementDiagnostic, err)
	}
	result, err := realm.request(d.owner, prepareRealm)
	if err != nil {
		// Keep the original failed Realm reachable. Its own cleanup/proofs must
		// complete before a later candidate or Host shutdown can proceed.
		return preparationFailed, errors.Join(retirementDiagnostic, err)
	}
	op.mu.Lock()
	op.view.Preview = result
	op.mu.Unlock()
	return callable, retirementDiagnostic
}

func (o *reloadOperation) observeCommit(originals []string, err error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.view.Commit = framehost.InstallationConclusion(err)
	o.view.OriginalInstances = originals
}

func commitPhase(err error) reloadPhase {
	switch framehost.InstallationConclusion(err) {
	case framehost.CommitIndeterminate:
		return commitUnknown
	case framehost.Committed:
		return commitReconciliationFailed
	default:
		return commitFailed
	}
}

func (d *development) status() event {
	d.mu.Lock()
	operation := d.operation
	d.mu.Unlock()
	if operation == nil {
		return event{Kind: "error", Error: "no development operation"}
	}
	view := operation.snapshot()
	result := event{Kind: "operation", Operation: &view}
	if len(view.OriginalInstances) == 0 && view.OriginalRealm == "" {
		return result
	}
	for _, observation := range d.host.Observations() {
		if (view.OriginalRealm != "" && observation.Realm == view.OriginalRealm) || slices.Contains(view.OriginalInstances, observation.ID) {
			result.Retirements = append(result.Retirements, retirementView{
				ID: observation.ID, Source: observation.Source, State: observation.State,
				ConsumerInstances: observation.ConsumerInstances, Uses: observation.Uses, Close: observation.Close,
			})
		}
	}
	return result
}

func (d *development) watch(ctx context.Context) {
	ticker := time.NewTicker(300 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		revision, err := d.build.observedInputs()
		if err != nil {
			d.emit(event{Kind: "error", Error: err.Error()})
			continue
		}
		operation, err := d.reload(revision, watchedReload)
		if err != nil {
			if !errors.Is(err, frame.ErrClosed) {
				d.emit(event{Kind: "error", Error: err.Error()})
			}
			return
		}
		if operation != nil {
			_, _ = operation.wait(ctx)
		}
	}
}

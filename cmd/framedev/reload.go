package main

import (
	"context"
	"crypto/rand"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/Tangerg/frame/sdk/go"
	framehost "github.com/Tangerg/frame/sdk/go/host"
	"github.com/Tangerg/frame/sdk/go/retirement"
	"github.com/Tangerg/frame/sdk/go/value"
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

type observedReload struct {
	revision value.Digest
	run      func(*development, *reloadOperation) (reloadPhase, error)
}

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
	Result            *value.JSON           `json:"result,omitempty"`
	Error             string                `json:"error,omitempty"`
}

// This is one application use case, not a second Host or execution ledger.
// Observers can leave; completion still belongs to the same operation.
type reloadOperation struct {
	expected framehost.InstallationRecord
	original *realmProcess
	mu       sync.Mutex
	view     reloadView
	reported chan struct{}
	err      error
	emit     func(event)
}

func (o *reloadOperation) report(phase reloadPhase) {
	o.mu.Lock()
	o.view.Phase = phase
	view := o.view
	o.mu.Unlock()
	o.emit(event{Kind: operationEvent, Operation: &view})
}

func (o *reloadOperation) snapshot() (reloadView, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	view := o.view
	view.OriginalInstances = slices.Clone(view.OriginalInstances)
	return view, o.err
}

func (o *reloadOperation) finish(phase reloadPhase, err error) {
	detail := retirement.Detail(err)
	o.mu.Lock()
	o.view.Phase, o.view.Complete, o.view.Error = phase, true, detail
	o.err = err
	view := o.view
	o.mu.Unlock()
	o.emit(event{Kind: operationEvent, Operation: &view})
	close(o.reported)
}

func (o *reloadOperation) complete() bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.view.Complete
}

// Shutdown joins the final event write before it can emit the closed event.
func (o *reloadOperation) waitReported(ctx context.Context) error {
	select {
	case <-o.reported:
		return nil
	case <-ctx.Done():
		return frame.ContextError(ctx)
	}
}

func (d *development) reload(observed observedReload, trigger reloadTrigger) (*reloadOperation, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closing {
		return nil, frame.ErrClosed
	}
	previous := d.operation
	if previous != nil {
		view, failure := previous.snapshot()
		if !view.Complete {
			return previous, nil
		}
		if trigger == watchedReload && view.ObservedInputs == observed.revision {
			return nil, nil
		}
		if failure != nil && framehost.InstallationConclusion(failure) != framehost.NotCommitted {
			return nil, errors.New("original installation requires authority recovery; observe the existing operation")
		}
		if errors.Is(failure, frame.ErrUnconfirmedRelease) {
			return nil, errors.New("original execution retirement is unconfirmed; rejoin shutdown")
		}
	}
	// Capture the original expected record before potentially slow build work.
	expected, _ := d.host.Installation(installationID)
	op := &reloadOperation{
		expected: expected, original: d.realm,
		view:     reloadView{ID: rand.Text(), Phase: building, ObservedInputs: observed.revision, Toolchain: d.toolchain},
		reported: make(chan struct{}), emit: d.emit,
	}
	d.operation = op
	go func() {
		if previous != nil {
			<-previous.reported
		}
		op.report(building)
		phase, err := observed.run(d, op)
		op.finish(phase, err)
	}()
	return op, nil
}

func (d *development) reloadBrowser(op *reloadOperation) (reloadPhase, error) {
	next, err := d.build.build(d.owner)
	if err != nil {
		return buildFailed, err
	}
	release := next.artifact.Release()
	op.mu.Lock()
	op.view.Release = release
	op.view.ClientDigest = next.clientDigest
	op.mu.Unlock()
	expected, oldRealm := op.expected, op.original
	sameRelease := expected.ID != "" && expected.Release == release
	originals, err := d.installCandidate(op, next.artifact.Plugin())
	if err != nil {
		return commitPhase(err), err
	}
	if sameRelease && expected.Enabled && oldRealm != nil && oldRealm.matches(next) {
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
	op.view.Result = result
	op.mu.Unlock()
	return callable, retirementDiagnostic
}

func (d *development) installCandidate(op *reloadOperation, plugin *framehost.Plugin) ([]string, error) {
	expected := op.expected
	desired := framehost.InstallationConfig{ID: installationID, Plugin: plugin, Configuration: expected.Configuration, Enabled: true}
	var originals []string
	var err error
	op.report(updating)
	if expected.ID == "" {
		_, err = d.host.Install(d.owner, desired)
	} else {
		originals, err = d.host.Update(d.owner, expected, desired)
	}
	op.observeCommit(originals, err)
	return originals, err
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

func (d *development) watch(ctx context.Context) {
	ticker := time.NewTicker(300 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		revision, err := d.observeReload()
		if err != nil {
			d.emit(errorEventOf(err))
			continue
		}
		operation, err := d.reload(revision, watchedReload)
		if err != nil {
			if !errors.Is(err, frame.ErrClosed) {
				d.emit(errorEventOf(err))
			}
			return
		}
		if operation != nil {
			_ = operation.waitReported(ctx)
		}
	}
}

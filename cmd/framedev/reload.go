package main

import (
	"context"
	"crypto/rand"
	"errors"
	"os"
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

type reloadView struct {
	ID                string                `json:"id"`
	Complete          bool                  `json:"complete"`
	Phase             reloadPhase           `json:"phase"`
	Release           value.Digest          `json:"release,omitempty"`
	Commit            framehost.CommitState `json:"commit,omitempty"`
	OriginalInstances []string              `json:"originalInstances,omitempty"`
	Preview           *preview              `json:"preview,omitempty"`
	Error             string                `json:"error,omitempty"`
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

func (o *reloadOperation) report(phase reloadPhase, failure error) {
	o.mu.Lock()
	o.view.Phase = phase
	if failure != nil {
		o.view.Error = failure.Error()
	}
	view := o.view
	o.mu.Unlock()
	o.emit(event{Kind: "operation", Operation: &view})
}

func (o *reloadOperation) snapshot() reloadView {
	o.mu.Lock()
	defer o.mu.Unlock()
	view := o.view
	view.Complete = o.complete()
	view.OriginalInstances = append([]string(nil), view.OriginalInstances...)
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

func (d *development) reload() (*reloadOperation, bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closing {
		return nil, false, frame.ErrClosed
	}
	if d.operation != nil && !d.operation.complete() {
		return d.operation, false, nil
	}
	if d.operation != nil {
		failure := d.operation.err
		if failure != nil && framehost.InstallationConclusion(failure) != framehost.NotCommitted {
			return nil, false, errors.New("original installation requires authority recovery; observe the existing operation")
		}
		if errors.Is(failure, frame.ErrUnconfirmedRelease) {
			return nil, false, errors.New("original Realm retirement is unconfirmed; rejoin shutdown")
		}
	}
	op := &reloadOperation{view: reloadView{ID: rand.Text(), Phase: building}, done: make(chan struct{}), emit: d.emit}
	d.operation = op
	// Capture the original expected record before potentially slow build work.
	expected, installed := d.host.Installation(installationID)
	oldRealm := d.realm
	go func() {
		op.err = d.performReload(op, expected, installed, oldRealm)
		if op.err != nil {
			op.mu.Lock()
			op.view.Error = op.err.Error()
			op.mu.Unlock()
		}
		close(op.done)
		view := op.snapshot()
		d.emit(event{Kind: "operation", Operation: &view})
	}()
	return op, true, nil
}

func (d *development) performReload(op *reloadOperation, expected framehost.InstallationRecord, installed bool, oldRealm *realmProcess) (returned error) {
	fail := func(phase reloadPhase, err error) error { op.report(phase, err); return err }
	op.report(building, nil)
	next, err := d.build.build(d.owner)
	if err != nil {
		return fail(buildFailed, err)
	}
	var ownedByRealm bool
	defer func() {
		if !ownedByRealm {
			returned = errors.Join(returned, os.RemoveAll(next.directory))
		}
	}()
	op.mu.Lock()
	op.view.Release = next.plugin.Revision()
	op.mu.Unlock()
	desired := framehost.InstallationConfig{ID: installationID, Plugin: next.plugin, Configuration: expected.Configuration, Enabled: true}
	sameRelease := installed && expected.Release == next.plugin.Revision()
	var originals []string
	for _, observation := range d.host.Observations() {
		if observation.Source.InstallationID == installationID && observation.Source.Release == expected.Release {
			originals = append(originals, observation.ID)
		}
	}
	d.source.add(next)
	op.report(updating, nil)
	if installed {
		err = d.host.Update(d.owner, expected, desired)
	} else {
		_, err = d.host.Install(d.owner, desired)
	}
	op.observeCommit(err)
	if err != nil {
		if framehost.InstallationConclusion(err) == framehost.NotCommitted && !sameRelease {
			d.source.remove(next.plugin.Revision())
		}
		return fail(commitPhase(err), err)
	}
	if sameRelease && expected.Enabled && oldRealm != nil && oldRealm.release.Release == expected.Release && oldRealm.matches(next.clientDigest) {
		op.report(unchanged, nil)
		return nil
	}
	op.mu.Lock()
	op.view.OriginalInstances = originals
	op.mu.Unlock()
	var retirementDiagnostic error
	if oldRealm != nil {
		op.report(draining, nil)
		released, err := oldRealm.close(d.owner)
		if !released {
			return fail(retirementFailed, errors.Join(frame.ErrUnconfirmedRelease, err))
		}
		retirementDiagnostic = err
	}
	op.report(retiring, nil)
	for _, original := range originals {
		if err := d.host.WaitInstanceRetired(d.owner, original); err != nil {
			return fail(retirementFailed, errors.Join(frame.ErrUnconfirmedRelease, retirementDiagnostic, err))
		}
	}
	if installed && !sameRelease {
		d.source.remove(expected.Release)
	}
	op.report(preparing, nil)
	realm, err := d.openRealm(next)
	ownedByRealm = realm != nil
	if err != nil {
		return fail(preparationFailed, errors.Join(retirementDiagnostic, err))
	}
	result, err := realm.request(d.owner, prepareRealm)
	if err != nil {
		// Keep the original failed Realm reachable. Its own cleanup/proofs must
		// complete before a later candidate or Host shutdown can proceed.
		return fail(preparationFailed, errors.Join(retirementDiagnostic, err))
	}
	op.mu.Lock()
	op.view.Preview = result
	op.mu.Unlock()
	op.report(callable, nil)
	return retirementDiagnostic
}

func (o *reloadOperation) observeCommit(err error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.view.Commit = framehost.InstallationConclusion(err)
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
	defer d.mu.Unlock()
	if d.operation == nil {
		return event{Kind: "error", Error: "no development operation"}
	}
	view := d.operation.snapshot()
	return event{Kind: "operation", Operation: &view}
}

func (d *development) watch(ctx context.Context, initial value.Digest) {
	previous := initial
	ticker := time.NewTicker(300 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		revision, err := sourceRevision(d.build.directory)
		if err != nil {
			d.emit(event{Kind: "error", Error: err.Error()})
			continue
		}
		if revision == previous {
			continue
		}
		operation, started, err := d.reload()
		if err != nil {
			if !errors.Is(err, frame.ErrClosed) {
				d.emit(event{Kind: "error", Error: err.Error()})
			}
			return
		}
		// Joining a build that began before this save cannot consume the edit.
		if started {
			previous = revision
		}
		_, _ = operation.wait(ctx)
	}
}

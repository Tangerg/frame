package main

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/sdk/go"
	framehost "github.com/Tangerg/frame/sdk/go/host"
	"github.com/Tangerg/frame/sdk/go/retirement"
	"github.com/Tangerg/frame/sdk/go/sqlite"
	"github.com/Tangerg/frame/sdk/go/value"
)

func TestStatusJoinsTheOriginalUseAndItsDurableBusinessHolder(t *testing.T) {
	const ownerID = "business.documents"
	retentionUnavailable := errors.New("business rows unavailable")
	unavailable := false
	schema := sqlite.OwnerSchema{
		ID:         ownerID,
		Statements: []string{`CREATE TABLE retained_documents (installation TEXT PRIMARY KEY, release TEXT)`},
		References: func(ctx context.Context, read sqlite.Reader, id framehost.InstallationID) ([]value.Digest, error) {
			if unavailable {
				return nil, retentionUnavailable
			}
			rows, err := read.QueryContext(ctx, `SELECT release FROM retained_documents WHERE installation=?`, id)
			if err != nil {
				return nil, err
			}
			defer rows.Close()
			var releases []value.Digest
			for rows.Next() {
				var release value.Digest
				if err := rows.Scan(&release); err != nil {
					return nil, err
				}
				releases = append(releases, release)
			}
			return releases, rows.Err()
		},
	}
	d := statusDevelopment(t, schema)
	ctx := t.Context()
	input, err := framehost.NewContract[string]("diagnostics.provider", "1")
	testcheck.NoError(t, err)
	testcheck.NoError(t, d.host.Register(input))
	var providerID, consumerID string
	provider := framehost.Unit{
		Declaration: framehost.UnitDeclaration{ID: "provider", Profile: framehost.NativeGo,
			Exports: []framehost.ExportDeclaration{{Name: "input", Contract: input.Ref()}},
		},
		Setup: func(_ context.Context, setup framehost.Setup) ([]framehost.ExportValue, error) {
			providerID = setup.InstanceID()
			return []framehost.ExportValue{framehost.Export("input", input).Value("source")}, nil
		},
	}
	expected := installForStatus(t, d.host, installationID, provider)
	consumer := framehost.Unit{
		Declaration: framehost.UnitDeclaration{ID: "consumer", Profile: framehost.NativeGo,
			Imports: []framehost.ImportDeclaration{{Slot: "input", Contract: input.Ref()}},
		},
		Setup: func(_ context.Context, setup framehost.Setup) ([]framehost.ExportValue, error) {
			consumerID = setup.InstanceID()
			_, err := framehost.Required("input", input).Get(setup)
			return nil, err
		},
	}
	application := installForStatus(t, d.host, "dependent", consumer)
	owner, err := d.store.Owner(ownerID)
	testcheck.NoError(t, err)
	testcheck.NoError(t, d.host.Admission().RegisterUseOwner(owner.UseOwner()))
	testcheck.NoError(t, owner.Update(ctx, func(ctx context.Context, tx sqlite.Executor) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO retained_documents VALUES(?,?)`, expected.ID, expected.Release)
		return err
	}))

	scope, err := d.host.Admission().OpenScope(ctx, "diagnostic-consumer")
	testcheck.NoError(t, err)
	use, err := d.host.AcquireUnit(ctx, "", application.Unit(consumer.Declaration.ID), framehost.UseConfig{
		Owner: frame.NewLifetime(ctx), Scope: scope,
	})
	testcheck.NoError(t, err)
	plugin, err := framehost.Define(framehost.Definition{Revision: value.Hash([]byte("replacement")), Units: []framehost.Unit{provider}})
	testcheck.NoError(t, err)
	replacement := framehost.InstallationConfig{ID: expected.ID, Plugin: plugin, Enabled: true}
	_, refused := d.host.Update(ctx, expected, replacement)
	testcheck.ErrorIs(t, refused, framehost.ErrInUse, "expected original Use to refuse replacement")
	d.operation = observedOperation(expected, nil, refused)
	status := d.status(ctx)
	view := status.Diagnostics
	if view.UseConflict == nil || view.UseConflict.ID != use.ID() || !reflect.DeepEqual(view.UseConflict.Binding, use.Binding()) {
		t.Fatalf("status lost original admission: %+v", view.UseConflict)
	}
	if len(view.Uses) != 1 || view.Uses[0].ID != use.ID() || view.Uses[0].Host == nil || view.Uses[0].Protection != nil {
		t.Fatalf("status lost the original in-memory Use: %+v", view.Uses)
	}
	providerView := instanceByID(t, view.Instances, providerID)
	consumerView := instanceByID(t, view.Instances, consumerID)
	if !slices.Equal(providerView.ConsumerInstances, []string{consumerID}) || !slices.Equal(consumerView.Uses, []string{use.ID()}) {
		t.Fatalf("status lost original holds: %+v, %+v", providerView, consumerView)
	}
	retained := framehost.RetainedDependency{OwnerID: ownerID, Dependency: framehost.ReleaseRef{InstallationID: expected.ID, Release: expected.Release}}
	if !slices.Equal(view.Retained, []framehost.RetainedDependency{retained}) {
		t.Fatalf("status lost committed business row: %+v", view.Retained)
	}

	unavailable = true
	failedRead := d.status(ctx)
	if len(failedRead.Diagnostics.Errors) != 1 || failedRead.Diagnostics.Errors[0].Source != retirement.RetentionSource ||
		failedRead.Operation.Error != status.Operation.Error || d.host.Admission().RecoveryError() != nil {
		t.Fatalf("a diagnostic failure changed the original update or admission: %+v", failedRead.Diagnostics)
	}
	unavailable = false
	if outcome, err := use.Close(ctx); err != nil || !outcome.Released {
		t.Fatalf("original Use did not close: %+v %v", outcome, err)
	}
	if after := d.status(ctx).Diagnostics.UseConflict; !reflect.DeepEqual(after, view.UseConflict) {
		t.Fatalf("original refusal changed after the Use closed: %+v", after)
	}
	_, refused = d.host.Update(ctx, expected, replacement)
	d.operation = observedOperation(expected, nil, refused)
	view = d.status(ctx).Diagnostics
	if view.RetainedConflict == nil || *view.RetainedConflict != retained || view.UseConflict != nil {
		t.Fatalf("status did not identify the durable refusal: %+v", view)
	}
}

func TestStatusKeepsWorkAndDurableExitHandoffDistinct(t *testing.T) {
	d := statusDevelopment(t)
	ctx := t.Context()
	var setup framehost.Setup
	expected := installForStatus(t, d.host, installationID, framehost.Unit{
		Declaration: framehost.UnitDeclaration{ID: "worker", Profile: framehost.NativeGo},
		Setup: func(_ context.Context, current framehost.Setup) ([]framehost.ExportValue, error) {
			setup = current
			return nil, nil
		},
	})
	_, err := d.host.ActivateUnit(ctx, "", expected.Unit("worker"))
	testcheck.NoError(t, err)
	work, err := setup.Lifetime().Hold()
	testcheck.NoError(t, err)
	defer work.Finish()
	attempt := framehost.NewAttempt(setup, "original-owner")
	state, err := d.store.RecordAttempt(ctx, attempt)
	if state != framehost.Committed || err != nil {
		t.Fatalf("record attempt: %v %v", state, err)
	}
	d.operation = observedOperation(expected, []string{attempt.ID}, nil)
	testcheck.NoError(t, d.host.RetireInstance(ctx, attempt.ID))
	exit := setup.Lifetime().BeginClose(frame.ErrClosed)
	blocked := d.status(ctx).Diagnostics
	instance := instanceByID(t, blocked.Instances, attempt.ID)
	if instance.Close == nil || instance.Close.ActiveWork != 1 || instance.Close.Released ||
		len(blocked.Executions) != 1 || blocked.Executions[0].State != framehost.AttemptApproved || blocked.Executions[0].Exit != nil {
		t.Fatalf("active Work was confused with durable settlement: %+v", blocked)
	}
	work.Finish()
	if outcome, err := exit.WaitReleased(ctx); !outcome.Released || err != nil {
		t.Fatalf("original lifetime did not release: %+v %v", outcome, err)
	}
	testcheck.NoError(t, d.host.WaitInstanceRetired(ctx, attempt.ID))

	subject := retirement.Subject{Expected: attempt.Source.ReleaseRef}
	orphaned := retirement.Observe(ctx, d.host, subject)
	if len(orphaned.Executions) != 1 || orphaned.Executions[0].ID != attempt.ID {
		t.Fatalf("pending protection disappeared with the live instance: %+v", orphaned)
	}
	proof := framehost.ExitProof{AttemptID: attempt.ID, Realm: attempt.Realm, ExitID: "original-exit", Kind: "runner", Evidence: []byte("original evidence")}
	testcheck.NoError(t, d.store.AcceptExit(ctx, proof))
	handoff := d.status(ctx).Diagnostics
	if len(handoff.Instances) != 0 || len(handoff.Executions) != 1 || handoff.Executions[0].State != framehost.AttemptHandoff ||
		handoff.Executions[0].Exit == nil || handoff.Executions[0].Exit.ID != proof.ExitID {
		t.Fatalf("handoff lost exit evidence or was shown as settled: %+v", handoff)
	}
	testcheck.NoError(t, d.store.ReleaseAttempt(ctx, proof))
	if unrelated := retirement.Observe(ctx, d.host, subject); len(unrelated.Executions) != 0 {
		t.Fatalf("settled history became a current blocker: %+v", unrelated)
	}
	released := d.status(ctx).Diagnostics.Executions[0]
	if released.State != framehost.AttemptReleased || released.ID != handoff.Executions[0].ID || !reflect.DeepEqual(released.Exit, handoff.Executions[0].Exit) {
		t.Fatalf("settlement changed original identity: %+v", released)
	}
}

func statusDevelopment(t *testing.T, owners ...sqlite.OwnerSchema) *development {
	t.Helper()
	store, err := sqlite.Open(t.Context(), sqlite.Config{
		Path: filepath.Join(t.TempDir(), "status.db"), Owners: owners, Admission: framehost.NewAdmission(),
	})
	testcheck.NoError(t, err)
	t.Cleanup(func() { testcheck.Check(t, store.Close()) })
	h, err := framehost.New(t.Context(), framehost.Config{Authority: store})
	testcheck.NoError(t, err)
	t.Cleanup(func() {
		_, err := h.Close(context.Background())
		testcheck.Check(t, err)
	})
	return &development{host: h, store: store}
}

func installForStatus(t *testing.T, h framehost.Host, id framehost.InstallationID, unit framehost.Unit) framehost.InstallationRecord {
	t.Helper()
	plugin, err := framehost.Define(framehost.Definition{Revision: value.Hash([]byte(id)), Units: []framehost.Unit{unit}})
	testcheck.NoError(t, err)
	record, err := h.Install(t.Context(), framehost.InstallationConfig{ID: id, Plugin: plugin, Enabled: true})
	testcheck.NoError(t, err)
	return record
}

func observedOperation(expected framehost.InstallationRecord, originalIDs []string, refusal error) *reloadOperation {
	phase := callable
	if refusal != nil {
		phase = commitPhase(refusal)
	}
	op := &reloadOperation{expected: expected, reported: make(chan struct{}), view: reloadView{ID: "original-update"}, emit: func(event) {}}
	op.observeCommit(originalIDs, refusal)
	op.finish(phase, refusal)
	return op
}

func instanceByID(t *testing.T, instances []retirement.Instance, id string) retirement.Instance {
	t.Helper()
	index := slices.IndexFunc(instances, func(instance retirement.Instance) bool { return instance.ID == id })
	if index < 0 {
		t.Fatalf("status lost instance %s", id)
	}
	return instances[index]
}

type failingInput struct{ failure error }

func (f failingInput) Read([]byte) (int, error) { return 0, f.failure }

func TestCommandReadingReportsOnlyAFailedRead(t *testing.T) {
	for _, test := range []struct {
		name   string
		input  io.Reader
		events int
	}{
		{"end of input", strings.NewReader("status\n"), 0},
		{"failed read", failingInput{errors.New("terminal detached")}, 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			commands := make(chan command, 1)
			var reported []event
			readCommands(test.input, commands, make(chan struct{}), func(value event) { reported = append(reported, value) })
			if len(reported) != test.events {
				t.Fatalf("reported %d read failures, want %d: %+v", len(reported), test.events, reported)
			}
			if test.events == 1 && (reported[0].Kind != errorEvent || !strings.Contains(reported[0].Error, "terminal detached")) {
				t.Fatalf("read failure lost its cause: %+v", reported[0])
			}
		})
	}
}

func TestExplicitStateIsClaimedOnCreation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state")
	state, err := claimState(path, "", "unused-")
	testcheck.NoError(t, err)
	testcheck.NoError(t, state.release(nil))
	_, err = os.Stat(path)
	testcheck.ErrorIs(t, err, nil, "explicit state must be retained")
	_, err = claimState(path, "", "unused-")
	testcheck.ErrorIs(t, err, fs.ErrExist, "a second session claimed the empty state")
}

func TestProcessStateOutsideProjectIsNotCreated(t *testing.T) {
	project, outside := t.TempDir(), t.TempDir()
	path := filepath.Join(outside, "state")
	_, err := claimState(path, project, "unused-")
	testcheck.Error(t, err, "claimed a process state directory outside the project")
	_, err = os.Stat(path)
	testcheck.ErrorIs(t, err, fs.ErrNotExist, "refused state directory was created")
}

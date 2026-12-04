// Package managed binds Frame's approved execution to a durable local runner
// and a selected stdio protocol. It never selects a provider.
package managed

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"reflect"
	"slices"
	"sync"
	"time"

	"github.com/Tangerg/frame/internal/runner"
	"github.com/Tangerg/frame/sdk/go"
	framehost "github.com/Tangerg/frame/sdk/go/host"
	"github.com/Tangerg/frame/sdk/go/process"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
)

// Program is an immutable distribution projection. Secret material belongs in
// Env, never Args or Configuration; CredentialRevision is an opaque revision.
type Program struct {
	Command            string
	ExecutableDigest   framevalue.Digest
	Args               []string
	Env                []string
	Directory          string
	CredentialRevision string
	Metadata           process.ExportMetadata
	// ReleaseContent transfers an acquired immutable-content lease to the instance.
	ReleaseContent func() error
}

type Source interface {
	Program(context.Context, framehost.UnitBinding) (Program, error)
}

// AttemptStore persists approvals and exit handoffs in the same authority as the Host.
// Its handle must be comparable so a driver cannot accept another Host's Setup.
type AttemptStore interface {
	framehost.Durable
	Valid() bool
	RecordAttempt(context.Context, framehost.Attempt) (framehost.CommitState, error)
	PendingAttempts(context.Context) ([]framehost.AttemptRecord, error)
	Attempt(context.Context, string) (framehost.AttemptRecord, error)
	ReleaseAttempt(context.Context, framehost.ExitProof) error
	SettleAttempt(context.Context, framehost.Attempt, framehost.ExitProof) error
	AcceptExit(context.Context, framehost.ExitProof) error
}

type Config struct {
	Supervisor    *Supervisor
	Store         AttemptStore
	Source        Source
	CloseTimeout  time.Duration
	MaxFrameBytes int
	Protocol      process.Protocol
}

type Driver struct {
	config  Config
	profile framehost.Profile
	// creating admits one creation at a time. The runner serializes creation
	// in its journal, where a queued request can no longer be withdrawn;
	// waiting here instead keeps cancellation a proof of non-dispatch.
	creating chan struct{}
	mu       sync.Mutex
	live     map[string]*execution
}

type execution struct {
	driver  *Driver
	attempt framehost.Attempt
	request runner.LaunchRequest
	ready   chan struct{}
	// Preparation writes this conclusion until ready closes. Retirement and
	// reconciliation cannot read it before that original preparation has ended.
	approvalCommit framehost.CommitState
	mu             sync.Mutex
	// cleanedUp records that the original local cleanup returned; only then
	// may Reconcile accept late exit evidence.
	cleanedUp bool
	session   process.Connection
	channel   *attachment
	launch    *runner.LaunchResult
	resource  frame.ResourceHandle
	cancel    context.CancelCauseFunc
}

func New(config Config) (*Driver, error) {
	authority := reflect.ValueOf(config.Store)
	if config.Supervisor == nil || config.Supervisor.control == nil || !authority.IsValid() || !authority.Comparable() || (authority.Kind() == reflect.Pointer && authority.IsNil()) || !config.Store.Valid() || config.Source == nil || config.CloseTimeout <= 0 {
		return nil, fmt.Errorf("%w: process driver requires runner, store, source and a close timeout", frame.ErrInvalid)
	}
	if err := process.ValidateFrameLimit(config.MaxFrameBytes); err != nil {
		return nil, err
	}
	if config.Protocol == nil {
		config.Protocol = process.Stdio{}
	}
	name := config.Protocol.Profile()
	if err := name.Validate(); err != nil {
		return nil, err
	}
	if name == framehost.NativeGo {
		return nil, fmt.Errorf("%w: reserved native profile", frame.ErrInvalid)
	}
	return &Driver{config: config, profile: name, creating: make(chan struct{}, 1), live: make(map[string]*execution)}, nil
}

func (d *Driver) Profile() framehost.Profile { return d.profile }

const (
	executionResourcePrefix = "local process "
	contentResourceName     = "process content"
)

func (d *Driver) Prepare(ctx context.Context, setup framehost.Setup) ([]framehost.ExportValue, error) {
	if setup.Durable() != framehost.Durable(d.config.Store) {
		return nil, framehost.ErrFenced
	}
	if err := setup.Unit().RequirePortable(); err != nil {
		return nil, err
	}
	program, content, err := d.program(ctx, setup)
	if err != nil {
		return nil, err
	}
	connection, err := d.config.Protocol.Prepare(setup, program.Metadata, d.config.MaxFrameBytes)
	if err != nil {
		return nil, err
	}
	if connection == nil {
		return nil, fmt.Errorf("%w: missing protocol connection", frame.ErrInvalid)
	}
	realm, err := d.currentRunner(ctx, setup.Epoch())
	if err != nil {
		return nil, err
	}
	attempt := framehost.NewAttempt(setup, realm)
	request := runner.LaunchRequest{
		AttemptRef: runnerAttempt(attempt), Command: program.Command, ExecutableDigest: program.ExecutableDigest,
		Args: program.Args, Env: program.Env, Directory: program.Directory,
		Configuration: setup.Binding().Configuration, CredentialRevision: program.CredentialRevision,
	}
	if err := request.Validate(); err != nil {
		return nil, err
	}
	ownedCtx, cancel := context.WithCancelCause(setup.Lifetime().Context())
	stopPreparation := context.AfterFunc(ctx, func() { cancel(frame.ContextError(ctx)) })
	defer stopPreparation()
	e := &execution{driver: d, attempt: attempt, request: request, ready: make(chan struct{}), cancel: cancel, approvalCommit: framehost.NotCommitted}
	var dependencies []frame.ResourceHandle
	if content.Valid() {
		dependencies = append(dependencies, content)
	}
	resource, err := setup.Own(frame.Resource{Name: executionResourcePrefix + attempt.ID, Cancel: cancel, Close: e.close}, dependencies...)
	if err != nil {
		cancel(err)
		return nil, err
	}
	e.resource = resource
	d.mu.Lock()
	d.live[attempt.ID] = e
	d.mu.Unlock()
	defer close(e.ready)
	e.approvalCommit = framehost.CommitIndeterminate
	state, err := d.config.Store.RecordAttempt(ctx, attempt)
	if state == framehost.Committed || state == framehost.NotCommitted {
		e.approvalCommit = state
	}
	if err != nil {
		return nil, err
	}
	if state != framehost.Committed {
		return nil, framehost.ErrRecoveryRequired
	}
	if err := frame.ContextError(ownedCtx); err != nil {
		return nil, err
	}
	return e.start(ownedCtx, connection)
}

func (d *Driver) program(ctx context.Context, setup framehost.Setup) (Program, frame.ResourceHandle, error) {
	var program Program
	// Preparation work keeps cleanup behind the original acquisition, including
	// a content lease returned together with a resolution error.
	content, err := setup.Cleanup(contentResourceName, func() error {
		if program.ReleaseContent == nil {
			return nil
		}
		return program.ReleaseContent()
	})
	if err != nil {
		return Program{}, frame.ResourceHandle{}, err
	}
	program, err = d.config.Source.Program(ctx, setup.Binding())
	if err == nil {
		program.Args = slices.Clone(program.Args)
		program.Env = slices.Clone(program.Env)
		program.Metadata = maps.Clone(program.Metadata)
	}
	if program.ReleaseContent == nil {
		return program, frame.ResourceHandle{}, errors.Join(err, content.ConfirmReleased(nil))
	}
	return program, content, err
}

// currentRunner fences older epochs and returns the identity of the runner
// that will own the child, which must already serve this epoch.
func (d *Driver) currentRunner(ctx context.Context, epoch uint64) (string, error) {
	if err := d.config.Supervisor.control.Fence(ctx, epoch); err != nil {
		return "", err
	}
	identity, err := d.config.Supervisor.control.Identity(ctx)
	if err != nil {
		return "", err
	}
	if identity.Fenced || identity.Epoch != epoch {
		return "", framehost.ErrFenced
	}
	return identity.ID, nil
}

func (e *execution) start(ctx context.Context, connection process.Connection) ([]framehost.ExportValue, error) {
	e.mu.Lock()
	// A zero result is unknown, never permission to release. Keep this original
	// invocation: an undispatched retry could not negate an earlier acceptance.
	e.launch = new(runner.LaunchResult)
	e.mu.Unlock()
	attempt := runnerAttempt(e.attempt)
	result, err := e.driver.launch(ctx, e.request)
	e.mu.Lock()
	*e.launch = result
	e.mu.Unlock()
	if err != nil {
		return nil, err
	}
	if result.AttemptRef != attempt || result.State != runner.Running {
		return nil, runner.ErrUnknown
	}
	attached, err := e.driver.config.Supervisor.control.Attach(ctx, attempt)
	if err != nil {
		return nil, err
	}
	channel := &attachment{ReadWriteCloser: attached}
	e.mu.Lock()
	e.channel, e.session = channel, connection
	e.mu.Unlock()
	return connection.Connect(ctx, channel)
}

// launch dispatches a durably admitted creation. Cancellation before dispatch
// keeps the runner's exact non-dispatch proof. Once dispatched, the original
// request is joined: cancellation could otherwise discard its acknowledgement
// and turn an ordinary close into an unknown creation.
func (d *Driver) launch(ctx context.Context, request runner.LaunchRequest) (runner.LaunchResult, error) {
	select {
	case d.creating <- struct{}{}:
		defer func() { <-d.creating }()
	case <-ctx.Done():
		return d.config.Supervisor.control.Launch(ctx, request)
	}
	if ctx.Err() != nil {
		return d.config.Supervisor.control.Launch(ctx, request)
	}
	return d.config.Supervisor.control.Launch(context.WithoutCancel(ctx), request)
}

func (e *execution) close(ctx context.Context) (frame.ReleaseState, error) {
	e.cancel(frame.ErrClosed)
	<-e.ready
	ctx, cancel := context.WithTimeout(ctx, e.driver.config.CloseTimeout)
	defer cancel()
	e.mu.Lock()
	session, channel := e.session, e.channel
	e.session, e.channel = nil, nil
	e.mu.Unlock()
	var transportErr error
	if session != nil {
		stopInterrupt := context.AfterFunc(ctx, func() { _ = channel.Close() })
		transportErr = session.Close(ctx)
		stopInterrupt()
	}
	if channel != nil {
		transportErr = errors.Join(transportErr, channel.Close())
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.cleanedUp = true
	if err := e.settle(ctx); err != nil {
		if settlementInterrupted(err) {
			go e.awaitRunner(context.WithoutCancel(ctx))
		}
		return frame.ResourceUnconfirmed, errors.Join(transportErr, err)
	}
	e.driver.forget(e.attempt.ID)
	return frame.ResourceReleased, transportErr
}

func settlementInterrupted(err error) bool {
	return errors.Is(err, frame.ErrProcessUnavailable) || errors.Is(err, context.DeadlineExceeded)
}

// The live execution retains its original content while the control connection
// is down. Each probe resumes the recorded handoff, including an accepted exit
// whose acknowledgement was interrupted. An unknown or fenced attempt stays
// unconfirmed and requires new evidence.
func (e *execution) awaitRunner(ctx context.Context) {
	budget := e.driver.config.CloseTimeout
	for {
		<-time.After(budget)
		probe, cancel := context.WithTimeout(ctx, budget)
		err := e.driver.Reconcile(probe, e.attempt.ID)
		cancel()
		if !settlementInterrupted(err) {
			return
		}
	}
}

func (e *execution) settle(ctx context.Context) error {
	if e.approvalCommit == framehost.NotCommitted {
		return nil
	}
	if e.launch == nil || e.launch.NotDispatched(e.request) {
		if e.approvalCommit == framehost.CommitIndeterminate {
			return e.driver.config.Store.SettleAttempt(ctx, e.attempt, undispatchedProof(e.attempt))
		}
		return e.driver.config.Store.ReleaseAttempt(ctx, undispatchedProof(e.attempt))
	}
	observed, err := e.driver.config.Supervisor.control.CloseAttempt(ctx, runnerAttempt(e.attempt))
	if err != nil {
		return err
	}
	return e.driver.release(ctx, e.attempt, observed)
}

func (e *execution) resumeSettlement(ctx context.Context) error {
	if e.approvalCommit != framehost.Committed {
		return e.settle(ctx)
	}
	record, err := e.driver.config.Store.Attempt(ctx, e.attempt.ID)
	if err != nil {
		return err
	}
	switch record.State() {
	case framehost.AttemptHandoff:
		return e.driver.settleExitHandoff(ctx, e.attempt, *record.Proof)
	case framehost.AttemptReleased:
		return nil
	}
	return e.settle(ctx)
}

func (d *Driver) forget(id string) {
	d.mu.Lock()
	delete(d.live, id)
	d.mu.Unlock()
}

func (d *Driver) release(ctx context.Context, attempt framehost.Attempt, observed runner.Observation) error {
	proof, err := runnerExitProof(attempt, observed)
	if err != nil {
		return err
	}
	if err := d.config.Store.AcceptExit(ctx, proof); err != nil {
		return err
	}
	return d.settleExitHandoff(ctx, attempt, proof)
}

func (d *Driver) settleExitHandoff(ctx context.Context, attempt framehost.Attempt, proof framehost.ExitProof) error {
	var receipt runner.ExitReceipt
	if err := framevalue.DecodeValue(proof.Evidence, &receipt, "runner exit receipt"); err != nil {
		return errors.Join(runner.ErrUnknown, err)
	}
	if err := receipt.Validate(); err != nil {
		return errors.Join(runner.ErrUnknown, err)
	}
	if proof.Kind != runnerExitProofKind || receipt.AttemptRef != runnerAttempt(attempt) || receipt.ProofID != proof.ExitID {
		return runner.ErrUnknown
	}
	if err := d.config.Supervisor.control.AcknowledgeExit(ctx, receipt); err != nil {
		return err
	}
	return d.config.Store.ReleaseAttempt(ctx, proof)
}

// A child's exit cannot prove that its protocol's host-side work has stopped.
// Reconcile accepts late evidence only after the original local cleanup completes.
func (d *Driver) Reconcile(ctx context.Context, id string) error {
	d.mu.Lock()
	e := d.live[id]
	d.mu.Unlock()
	if e == nil {
		return framehost.ErrUnavailable
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.cleanedUp {
		return fmt.Errorf("%w: process reconciliation requires completed local cleanup", frame.ErrInvalid)
	}
	if err := e.resumeSettlement(ctx); err != nil {
		return err
	}
	if err := e.resource.ConfirmReleased(nil); err != nil {
		return err
	}
	d.forget(id)
	return nil
}

// Recover seals old creation before examining absence. Only the same live
// runner can prove an old attempt did not start or has actually exited.
func (d *Driver) Recover(ctx context.Context) error {
	records, err := d.config.Store.PendingAttempts(ctx)
	if err != nil {
		return err
	}
	pending := slices.DeleteFunc(records, func(record framehost.AttemptRecord) bool {
		return record.Attempt.Profile != d.profile
	})
	if len(pending) == 0 {
		return nil
	}
	identity, err := d.config.Supervisor.control.Identity(ctx)
	if err != nil {
		return err
	}
	if err := d.config.Supervisor.control.Fence(ctx, d.config.Store.Epoch()); err != nil {
		return err
	}
	var failures error
	for _, record := range pending {
		failures = errors.Join(failures, d.recoverAttempt(ctx, identity, record))
	}
	return failures
}

func (d *Driver) recoverAttempt(ctx context.Context, identity runner.Identity, record framehost.AttemptRecord) error {
	attempt := record.Attempt
	if record.State() == framehost.AttemptHandoff {
		return d.settleExitHandoff(ctx, attempt, *record.Proof)
	}
	if attempt.Epoch >= d.config.Store.Epoch() {
		return runner.ErrUnknown
	}
	if attempt.Realm != identity.ID {
		// A replacement authority may replay the original durable exit but
		// cannot stop a surviving process whose wait identity it never owned.
		observed, err := d.config.Supervisor.control.Inspect(ctx, runnerAttempt(attempt))
		if err == nil {
			err = d.release(ctx, attempt, observed)
		}
		if err != nil {
			return errors.Join(runner.ErrUnknown, err)
		}
		return nil
	}
	observed, err := d.config.Supervisor.control.CloseAttempt(ctx, runnerAttempt(attempt))
	if errors.Is(err, runner.ErrNotFound) {
		return d.releaseAbsentAttempt(ctx, attempt)
	}
	if err != nil {
		return err
	}
	return d.release(ctx, attempt, observed)
}

// runnerAttempt identifies the execution named by a durable Host approval.
func runnerAttempt(attempt framehost.Attempt) runner.AttemptRef {
	return runner.AttemptRef{AttemptID: attempt.ID, Epoch: attempt.Epoch, RunnerID: attempt.Realm}
}

func (d *Driver) releaseAbsentAttempt(ctx context.Context, attempt framehost.Attempt) error {
	request := runnerAttempt(attempt)
	proof, err := d.config.Supervisor.control.ProveAbsent(ctx, request)
	if err == nil {
		err = proof.Validate(request)
	}
	if err != nil {
		return errors.Join(runner.ErrUnknown, err)
	}
	exit, err := absenceExitProof(attempt, proof)
	if err != nil {
		return err
	}
	return d.config.Store.ReleaseAttempt(ctx, exit)
}

type attachment struct {
	io.ReadWriteCloser
	once sync.Once
	err  error
}

func (a *attachment) Close() error {
	a.once.Do(func() { a.err = a.ReadWriteCloser.Close() })
	return a.err
}

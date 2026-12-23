// Package managed binds Frame's approved execution to a durable local runner
// and a selected stdio protocol. It never selects a provider.
package managed

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/Tangerg/frame/internal/runner"
	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/runtime/transport"
	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
	"github.com/Tangerg/frame/sdk/go/wire"
	"github.com/samber/lo"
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
	Metadata           transport.ExportMetadata
	// ReleaseContent transfers an acquired immutable-content lease to the instance.
	ReleaseContent func() error
}

type Source interface {
	Program(context.Context, framehost.UnitBinding) (Program, error)
}

// AttemptStore persists approvals and exit handoffs in the same authority as the
// Host. AcceptExit stores a proof before the runner learns that its exit is
// known, and the attempt stays pending until that acknowledgement is settled.
type AttemptStore interface {
	framehost.AttemptStore
	PendingAttempts(context.Context) ([]framehost.AttemptRecord, error)
	AcceptExit(context.Context, framehost.ExitProof) error
}

type Config struct {
	Supervisor    *Supervisor
	Host          framehost.Host
	Source        Source
	CloseTimeout  time.Duration
	MaxFrameBytes int
	Protocol      transport.Protocol
}

type Driver struct {
	config  Config
	store   AttemptStore
	profile frame.Profile
	// creating admits one creation at a time. The runner serializes creation
	// in its journal, where a queued request can no longer be withdrawn;
	// waiting here instead keeps cancellation a proof of non-dispatch.
	creating chan struct{}
	mu       sync.Mutex
	live     map[string]*execution
}

// execution is one approved process and what is left to settle about it. Its
// Lifetime closes it only after the preparation that filled it has ended.
type execution struct {
	driver     *Driver
	attempt    framehost.Attempt
	protection *framehost.AttemptProtection
	resource   frame.ResourceHandle
	// dispatched holds unless the request provably never left this driver.
	dispatched bool
	session    transport.Connection
	channel    io.ReadWriteCloser

	// mu serializes the attempts to settle this execution.
	mu sync.Mutex
	// cleanedUp records that the original local cleanup returned; only then
	// may Reconcile accept late exit evidence.
	cleanedUp bool
	// exit is the proof that the Host's authority has stored.
	exit *framehost.ExitProof
}

func New(config Config) (*Driver, error) {
	if !config.Host.Valid() || config.Supervisor == nil || lo.IsNil(config.Source) || config.CloseTimeout <= 0 {
		return nil, fmt.Errorf("%w: process driver requires a host, supervisor, source and a close timeout", frame.ErrInvalid)
	}
	store, ok := config.Host.Durable().(AttemptStore)
	if !ok {
		return nil, fmt.Errorf("%w: host authority does not store managed attempts", frame.ErrInvalid)
	}
	if err := wire.ValidateFrameLimit(config.MaxFrameBytes); err != nil {
		return nil, err
	}
	if config.Protocol == nil {
		config.Protocol = transport.Stdio{}
	} else if lo.IsNil(config.Protocol) {
		return nil, fmt.Errorf("%w: nil process protocol", frame.ErrInvalid)
	}
	name := config.Protocol.Profile()
	if err := name.Validate(); err != nil {
		return nil, err
	}
	if name == frame.NativeGo {
		return nil, fmt.Errorf("%w: reserved native profile", frame.ErrInvalid)
	}
	return &Driver{config: config, store: store, profile: name, creating: make(chan struct{}, 1), live: make(map[string]*execution)}, nil
}

func (d *Driver) Profile() frame.Profile { return d.profile }

const (
	executionResourcePrefix = "local process "
	contentResourceName     = "process content"
)

func (d *Driver) Prepare(ctx context.Context, setup framehost.Setup) ([]frame.ExportValue, error) {
	if !d.config.Host.OwnsSetup(setup) {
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
	if lo.IsNil(connection) {
		return nil, fmt.Errorf("%w: protocol %s returned no connection", frame.ErrInvalid, d.profile)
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
	e := &execution{driver: d, attempt: attempt, protection: framehost.NewAttemptProtection(d.store, attempt)}
	var dependencies []frame.ResourceHandle
	if content.Valid() {
		dependencies = append(dependencies, content)
	}
	e.resource, err = setup.Own(frame.Resource{Name: executionResourcePrefix + attempt.ID, Close: e.close}, dependencies...)
	if err != nil {
		return nil, err
	}
	d.mu.Lock()
	d.live[attempt.ID] = e
	d.mu.Unlock()
	if err := e.protection.Approve(ctx); err != nil {
		return nil, err
	}
	channel, err := e.start(ctx, request)
	if err != nil {
		return nil, err
	}
	e.session, e.channel = connection, channel
	// The session outlives this preparation, whose cancellation still ends it.
	sessionCtx, cancel := context.WithCancelCause(setup.Lifetime().Context())
	stop := context.AfterFunc(ctx, func() { cancel(frame.ContextError(ctx)) })
	defer stop()
	return connection.Connect(sessionCtx, channel)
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

func (e *execution) start(ctx context.Context, request runner.LaunchRequest) (io.ReadWriteCloser, error) {
	result, err := e.driver.launch(ctx, request)
	e.dispatched = !result.NotDispatched(request)
	if err != nil {
		return nil, err
	}
	if result.AttemptRef != request.AttemptRef || result.State != runner.Running {
		return nil, runner.ErrUnknown
	}
	return e.driver.config.Supervisor.control.Attach(ctx, request.AttemptRef)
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
	ctx, cancel := context.WithTimeout(ctx, e.driver.config.CloseTimeout)
	defer cancel()
	disconnectErr := e.disconnect(ctx)
	e.mu.Lock()
	defer e.mu.Unlock()
	e.cleanedUp = true
	if err := e.settle(ctx); err != nil {
		if settlementInterrupted(err) {
			go e.awaitRunner(context.WithoutCancel(ctx))
		}
		return frame.ResourceUnconfirmed, errors.Join(disconnectErr, err)
	}
	e.driver.forget(e.attempt.ID)
	return frame.ResourceReleased, disconnectErr
}

// disconnect ends the session and then its stream. A session that outlasts the
// close deadline loses the stream it is waiting for.
func (e *execution) disconnect(ctx context.Context) error {
	if e.session == nil {
		return nil
	}
	stopInterrupt := context.AfterFunc(ctx, func() { _ = e.channel.Close() })
	err := e.session.Close(ctx)
	stopInterrupt()
	return errors.Join(err, e.channel.Close())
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

// settle ends this execution's protection. Repeating it continues with the exit
// that is already stored and never asks the runner to stop the process again.
func (e *execution) settle(ctx context.Context) error {
	if !e.dispatched {
		return e.protection.Settle(ctx, undispatchedProof(e.attempt))
	}
	if e.exit == nil {
		observed, err := e.driver.config.Supervisor.control.CloseAttempt(ctx, runnerAttempt(e.attempt))
		if err != nil {
			return err
		}
		exit, err := e.driver.storeExit(ctx, e.attempt, observed)
		if err != nil {
			return err
		}
		e.exit = &exit
	}
	return e.driver.handOff(ctx, e.attempt, *e.exit)
}

func (d *Driver) forget(id string) {
	d.mu.Lock()
	delete(d.live, id)
	d.mu.Unlock()
}

func (d *Driver) release(ctx context.Context, attempt framehost.Attempt, observed runner.Observation) error {
	proof, err := d.storeExit(ctx, attempt, observed)
	if err != nil {
		return err
	}
	return d.handOff(ctx, attempt, proof)
}

func (d *Driver) storeExit(ctx context.Context, attempt framehost.Attempt, observed runner.Observation) (framehost.ExitProof, error) {
	proof, err := runnerExitProof(attempt, observed)
	if err != nil {
		return framehost.ExitProof{}, err
	}
	return proof, d.store.AcceptExit(ctx, proof)
}

// handOff acknowledges a stored exit to its runner and then settles the attempt.
func (d *Driver) handOff(ctx context.Context, attempt framehost.Attempt, proof framehost.ExitProof) error {
	receipt, err := exitReceipt(attempt, proof)
	if err != nil {
		return err
	}
	if err := d.config.Supervisor.control.AcknowledgeExit(ctx, receipt); err != nil {
		return err
	}
	return d.store.SettleAttempt(ctx, attempt, proof)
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
	if err := e.settle(ctx); err != nil {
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
	records, err := d.store.PendingAttempts(ctx)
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
	if err := d.config.Supervisor.control.Fence(ctx, d.config.Host.Epoch()); err != nil {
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
		return d.handOff(ctx, attempt, *record.Proof)
	}
	if attempt.Epoch >= d.config.Host.Epoch() {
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
	proof, err := d.config.Supervisor.control.ProveAbsent(ctx, runnerAttempt(attempt))
	if err != nil {
		return errors.Join(runner.ErrUnknown, err)
	}
	exit, err := absenceExitProof(attempt, proof)
	if err != nil {
		return err
	}
	return d.store.SettleAttempt(ctx, attempt, exit)
}

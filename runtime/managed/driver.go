// Package managed runs units as child processes that speak a stdio protocol. A
// runner starts the processes and proves their exit.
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

// Program is the process that runs a unit. Secrets belong only in Env;
// CredentialRevision names their current version without revealing them.
type Program struct {
	Command            string
	ExecutableDigest   framevalue.Digest
	Args               []string
	Env                []string
	Directory          string
	CredentialRevision string
	Metadata           transport.ExportMetadata
	// ReleaseContent, if set, is called once the process has exited or will
	// never start.
	ReleaseContent func() error
}

type Source interface {
	Program(context.Context, framehost.UnitBinding) (Program, error)
}

// AttemptStore keeps attempts and the proofs of their exits. After AcceptExit
// an attempt stays pending until SettleAttempt.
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
	config   Config
	store    AttemptStore
	profile  frame.Profile
	creating chan struct{}
	mu       sync.Mutex
	live     map[string]*execution
}

type execution struct {
	driver     *Driver
	attempt    framehost.Attempt
	protection *framehost.AttemptProtection
	resource   frame.ResourceHandle
	dispatched bool
	session    transport.Connection
	channel    io.ReadWriteCloser

	mu         sync.Mutex
	cleanedUp  bool
	storedExit *framehost.ExitProof
}

func New(config Config) (*Driver, error) {
	if !config.Host.Valid() || config.Supervisor == nil || lo.IsNil(config.Source) || config.CloseTimeout <= 0 {
		return nil, fmt.Errorf("%w: a process driver needs a Host, a Supervisor, a Source and a positive CloseTimeout", frame.ErrInvalid)
	}
	store, ok := config.Host.Durable().(AttemptStore)
	if !ok {
		return nil, fmt.Errorf("%w: the durable authority of the Host does not store attempts of processes; use one that does, such as sqlite.Store", frame.ErrInvalid)
	}
	if err := wire.ValidateFrameLimit(config.MaxFrameBytes); err != nil {
		return nil, err
	}
	if config.Protocol == nil {
		config.Protocol = transport.Stdio{}
	} else if lo.IsNil(config.Protocol) {
		return nil, fmt.Errorf("%w: Protocol is a nil pointer", frame.ErrInvalid)
	}
	name := config.Protocol.Profile()
	if err := name.Validate(); err != nil {
		return nil, err
	}
	if name == frame.NativeGo {
		return nil, fmt.Errorf("%w: the profile %s is reserved for units inside the Host", frame.ErrInvalid, name)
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
		return nil, fmt.Errorf("%w: the Setup belongs to another Host than the driver", framehost.ErrFenced)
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
	if err := d.config.Supervisor.control.Fence(ctx, setup.Epoch()); err != nil {
		return nil, err
	}
	realm, err := d.config.Supervisor.Identity(ctx)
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
	return connection.Connect(ctx, channel)
}

func (d *Driver) program(ctx context.Context, setup framehost.Setup) (Program, frame.ResourceHandle, error) {
	var program Program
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

func (e *execution) start(ctx context.Context, request runner.LaunchRequest) (io.ReadWriteCloser, error) {
	if err := e.launch(ctx, request); err != nil {
		return nil, err
	}
	return e.driver.config.Supervisor.control.Attach(ctx, request.AttemptRef)
}

func (e *execution) launch(ctx context.Context, request runner.LaunchRequest) error {
	select {
	case e.driver.creating <- struct{}{}:
		defer func() { <-e.driver.creating }()
	case <-ctx.Done():
	}
	if err := frame.ContextError(ctx); err != nil {
		return err
	}
	_, err := e.driver.config.Supervisor.control.Launch(context.WithoutCancel(ctx), request)
	e.dispatched = !errors.Is(err, runner.ErrNotDispatched)
	return err
}

func (e *execution) close(ctx context.Context) (frame.ReleaseState, error) {
	ctx, cancel := context.WithTimeout(ctx, e.driver.config.CloseTimeout)
	defer cancel()
	disconnectErr := e.disconnect(ctx)
	e.mu.Lock()
	defer e.mu.Unlock()
	e.cleanedUp = true
	if err := e.settleLocked(ctx); err != nil {
		if settlementInterrupted(err) {
			go e.awaitRunner(context.WithoutCancel(ctx))
		}
		return frame.ResourceUnconfirmed, errors.Join(disconnectErr, err)
	}
	e.driver.forget(e.attempt.ID)
	return frame.ResourceReleased, disconnectErr
}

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

func (e *execution) settleLocked(ctx context.Context) error {
	if !e.dispatched {
		return e.protection.Settle(ctx, undispatchedProof(e.attempt))
	}
	if e.storedExit == nil {
		observed, err := e.driver.config.Supervisor.control.CloseAttempt(ctx, runnerAttempt(e.attempt))
		if err != nil {
			return err
		}
		exit, err := e.driver.storeExit(ctx, e.attempt, observed)
		if err != nil {
			return err
		}
		e.storedExit = &exit
	}
	return e.driver.handOff(ctx, e.attempt, *e.storedExit)
}

func (d *Driver) forget(id string) {
	d.mu.Lock()
	delete(d.live, id)
	d.mu.Unlock()
}

func (d *Driver) storeExit(ctx context.Context, attempt framehost.Attempt, observed runner.Observation) (framehost.ExitProof, error) {
	proof, err := runnerExitProof(attempt, observed)
	if err != nil {
		return framehost.ExitProof{}, err
	}
	return proof, d.store.AcceptExit(ctx, proof)
}

func (d *Driver) handOff(ctx context.Context, attempt framehost.Attempt, proof framehost.ExitProof) error {
	receipt, err := exitReceipt(proof)
	if err != nil {
		return err
	}
	if err := d.config.Supervisor.control.AcknowledgeExit(ctx, receipt); err != nil {
		return err
	}
	return d.store.SettleAttempt(ctx, attempt, proof)
}

// Reconcile settles an execution whose exit could not be confirmed when it was
// closed. It fails until the local cleanup has finished.
func (d *Driver) Reconcile(ctx context.Context, id string) error {
	d.mu.Lock()
	e := d.live[id]
	d.mu.Unlock()
	if e == nil {
		return fmt.Errorf("%w: attempt %s is settled or belongs to another driver", framehost.ErrUnavailable, id)
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.cleanedUp {
		return fmt.Errorf("%w: attempt %s is not closed yet", frame.ErrInvalid, id)
	}
	if err := e.settleLocked(ctx); err != nil {
		return err
	}
	if err := e.resource.ConfirmReleased(nil); err != nil {
		return err
	}
	d.forget(id)
	return nil
}

// Recover settles the attempts that earlier Hosts left pending. An attempt
// whose exit the runner cannot prove stays pending, and Recover returns an
// error.
func (d *Driver) Recover(ctx context.Context) error {
	records, err := d.store.PendingAttempts(ctx)
	if err != nil {
		return err
	}
	epoch := d.config.Host.Epoch()
	left := slices.DeleteFunc(records, func(record framehost.AttemptRecord) bool {
		return record.Attempt.Profile != d.profile || record.Attempt.Epoch >= epoch
	})
	if len(left) == 0 {
		return nil
	}
	if err := d.config.Supervisor.control.Fence(ctx, epoch); err != nil {
		return err
	}
	var failures error
	for _, record := range left {
		failures = errors.Join(failures, d.recoverAttempt(ctx, record))
	}
	return failures
}

func (d *Driver) recoverAttempt(ctx context.Context, record framehost.AttemptRecord) error {
	attempt := record.Attempt
	if record.State() == framehost.AttemptHandoff {
		return d.handOff(ctx, attempt, *record.Proof)
	}
	observed, err := d.config.Supervisor.control.CloseAttempt(ctx, runnerAttempt(attempt))
	if errors.Is(err, runner.ErrNotFound) {
		return d.releaseAbsentAttempt(ctx, attempt)
	}
	if err != nil {
		return err
	}
	proof, err := d.storeExit(ctx, attempt, observed)
	if err != nil {
		return err
	}
	return d.handOff(ctx, attempt, proof)
}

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

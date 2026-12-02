package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"time"

	"github.com/Tangerg/frame"
	framehost "github.com/Tangerg/frame/host"
	"github.com/Tangerg/frame/internal/localfile"
	"github.com/Tangerg/frame/process"
	"github.com/Tangerg/frame/process/runner"
	"github.com/Tangerg/frame/sqlite"
	"github.com/Tangerg/frame/value"
)

const (
	processCommand      = "process"
	nodeRuntime         = "node"
	pythonRuntime       = "python"
	pythonExecutable    = "python3"
	processUnit         = "worker"
	scriptLauncher      = "#!/bin/sh\nexec \"$@\"\n"
	scriptLauncherFile  = "launch"
	readinessTimeout    = 10 * time.Second
	processCloseTimeout = 5 * time.Second
	processFrameLimit   = 1 << 20
)

type processTarget struct {
	directory, state             string
	interpreter, entry, language string
	diagnostics                  io.Writer
	toolchain                    buildToolchain
	launcherDigest               value.Digest
	contract                     framehost.Contract[frame.Service]
	export                       string
	probe                        frame.Invocation
	scope                        framehost.ScopeGrant
	runner                       *runner.Server
	runnerDirectory              string
	served                       chan struct{}
	serveError                   error

	mu     sync.Mutex
	staged *scriptCandidate
}

type scriptCandidate struct {
	plugin *framehost.Plugin
	entry  string
}

type scriptInput struct {
	data     []byte
	revision value.Digest
}

func runProcess(args []string) error {
	flags := flag.NewFlagSet("framedev process", flag.ContinueOnError)
	author := flags.String("author", ".", "author project directory")
	language := flags.String("runtime", "", "node or python")
	interpreter := flags.String("interpreter", "", "runtime executable or virtual environment interpreter")
	entry := flags.String("entry", "", "project-relative Node module or Python entry script")
	descriptor := flags.String("contract", "", "project-relative portable capability descriptor")
	version := flags.String("contract-version", "1", "exact service contract version")
	name := flags.String("export", "worker", "name exported by the worker unit")
	method := flags.String("query", "", "approved unary query used for readiness")
	input := flags.String("input", "null", "JSON input to the readiness query")
	requestedState := flags.String("state", "", "empty directory inside the author project (default: a new private directory)")
	var mode runMode
	flags.Var(&mode, "once", "prepare, query and join one process")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if flags.NArg() != 0 || !filepath.IsLocal(*entry) || !filepath.IsLocal(*descriptor) ||
		!frame.ValidName(*name) || !frame.ValidName(*method) {
		return errors.New("framedev process requires a relative entry, contract and exact query")
	}
	if runtime.GOOS == "windows" {
		return errors.New("framedev process requires a POSIX interpreter launcher")
	}
	executable, err := processInterpreter(*language, *interpreter)
	if err != nil {
		return err
	}
	directory, err := filepath.Abs(*author)
	if err != nil {
		return err
	}
	directory, err = filepath.EvalSymlinks(directory)
	if err != nil {
		return err
	}
	contract, probe, err := readinessProbe(filepath.Join(directory, *descriptor), *version, *method, *input)
	if err != nil {
		return err
	}
	p := &processTarget{directory: directory, diagnostics: os.Stderr,
		interpreter: executable, entry: filepath.Join(directory, *entry), language: *language, launcherDigest: value.Hash([]byte(scriptLauncher)),
		contract: contract, export: *name, probe: probe}
	runtimeVersion, err := toolVersion(executable, directory, p.diagnostics)
	if err != nil {
		return err
	}
	p.toolchain.Platform = runtime.GOOS + "/" + runtime.GOARCH
	if p.language == nodeRuntime {
		p.toolchain.Node = runtimeVersion
	} else {
		p.toolchain.Python = runtimeVersion
	}
	state, err := claimState(*requestedState, directory, ".frame-process-")
	if err != nil {
		return err
	}
	d, observed, err := p.open(state)
	if err != nil {
		return state.release(err)
	}
	return runDevelopment(d, observed, mode, state)
}

func processInterpreter(language, requested string) (string, error) {
	var executable string
	switch language {
	case nodeRuntime:
		executable = nodeRuntime
	case pythonRuntime:
		executable = pythonExecutable
	default:
		return "", errors.New("framedev process requires -runtime node or python")
	}
	if requested != "" {
		executable = requested
	}
	executable, err := exec.LookPath(executable)
	if err != nil {
		return "", err
	}
	return filepath.Abs(executable)
}

// readinessProbe admits the readiness query against its contract before any
// process starts, so a query the contract cannot serve never launches one.
func readinessProbe(descriptorPath, version, method, input string) (framehost.Contract[frame.Service], frame.Invocation, error) {
	descriptor, err := localfile.ReadRegular(descriptorPath, maxAuthorInputBytes)
	if err != nil {
		return framehost.Contract[frame.Service]{}, frame.Invocation{}, err
	}
	capability, err := frame.ParseCapability(descriptor)
	if err != nil {
		return framehost.Contract[frame.Service]{}, frame.Invocation{}, err
	}
	contract, err := framehost.NewPortableContract[frame.Service](version, capability)
	if err != nil {
		return framehost.Contract[frame.Service]{}, frame.Invocation{}, err
	}
	data, err := value.ParseJSON([]byte(input))
	if err != nil {
		return framehost.Contract[frame.Service]{}, frame.Invocation{}, err
	}
	probe, err := frame.NewQueryInvocation(method, data)
	if err != nil {
		return framehost.Contract[frame.Service]{}, frame.Invocation{}, err
	}
	query, found := capability.Method(method)
	if !found || query.Streaming() {
		return framehost.Contract[frame.Service]{}, frame.Invocation{}, frame.ErrContractMismatch
	}
	if err := query.ValidateInvocation(probe); err != nil {
		return framehost.Contract[frame.Service]{}, frame.Invocation{}, err
	}
	return contract, probe, nil
}

func (p *processTarget) open(state developmentState) (*development, observedReload, error) {
	resolved, err := filepath.EvalSymlinks(state.path)
	if err != nil {
		return nil, observedReload{}, err
	}
	if relative, err := filepath.Rel(p.directory, resolved); err != nil || relative == "." || !filepath.IsLocal(relative) {
		return nil, observedReload{}, errors.New("development state must be inside the author project")
	}
	p.state = resolved
	observed, err := p.observeReload()
	if err != nil {
		return nil, observedReload{}, err
	}
	d, err := openProcessDevelopment(p)
	return d, observed, err
}

func openProcessDevelopment(p *processTarget) (_ *development, returned error) {
	ctx := context.Background()
	// The interpreter keeps its installed path for venv and OS signing. Exec
	// transfers the original child to it without creating a supervisor process.
	if err := os.WriteFile(filepath.Join(p.state, scriptLauncherFile), []byte(scriptLauncher), 0o500); err != nil {
		return nil, err
	}
	controlDirectory, err := os.MkdirTemp("", "frame-dev-runner-")
	if err != nil {
		return nil, err
	}
	defer func() {
		if returned != nil {
			returned = errors.Join(returned, os.RemoveAll(controlDirectory))
		}
	}()
	resolved, err := filepath.EvalSymlinks(controlDirectory)
	if err != nil {
		return nil, err
	}
	originalRunner, err := runner.Open(runner.Config{Directory: controlDirectory, Stderr: os.Stderr})
	if err != nil {
		return nil, err
	}
	defer func() {
		if returned != nil {
			returned = errors.Join(returned, originalRunner.Close())
		}
	}()
	socket := filepath.Join(resolved, "control")
	client, err := runner.NewClient(socket)
	if err != nil {
		return nil, err
	}
	store, err := sqlite.Open(ctx, sqlite.Config{Path: filepath.Join(p.state, "development.db"), Admission: framehost.NewAdmission()})
	if err != nil {
		return nil, err
	}
	defer func() {
		if returned != nil {
			returned = errors.Join(returned, store.Close())
		}
	}()
	host, err := framehost.New(ctx, framehost.Config{Authority: store})
	if err != nil {
		return nil, err
	}
	defer func() {
		if returned != nil {
			_, err := host.Close(ctx)
			returned = errors.Join(returned, err)
		}
	}()
	if err := host.Register(p.contract); err != nil {
		return nil, err
	}
	driver, err := process.New(process.Config{Runner: client, Store: store, Source: p, CloseTimeout: processCloseTimeout, MaxFrameBytes: processFrameLimit})
	if err != nil {
		return nil, err
	}
	if err := host.RegisterDriver(driver); err != nil {
		return nil, err
	}
	p.scope, err = host.Admission().OpenScope(ctx, "development:process")
	if err != nil {
		return nil, err
	}
	listener, err := originalRunner.Listen(socket)
	if err != nil {
		return nil, err
	}
	p.runner, p.runnerDirectory, p.served = originalRunner, controlDirectory, make(chan struct{})
	go func() {
		p.serveError = originalRunner.Serve(ctx, listener)
		close(p.served)
	}()
	owner, cancel := context.WithCancel(ctx)
	return &development{process: p, host: host, store: store, toolchain: p.toolchain, owner: owner, cancel: cancel, emit: eventEmitter()}, nil
}

func (p *processTarget) observeReload() (observedReload, error) {
	data, err := localfile.ReadRegular(p.entry, maxAuthorInputBytes)
	if errors.Is(err, os.ErrNotExist) {
		return observedReload{run: func(*development, *reloadOperation) (reloadPhase, error) {
			return buildFailed, err
		}}, nil
	}
	if err != nil {
		return observedReload{}, err
	}
	input := scriptInput{data: data, revision: value.Hash(data)}
	return observedReload{revision: input.revision, run: func(d *development, op *reloadOperation) (reloadPhase, error) {
		return d.reloadProcess(op, input)
	}}, nil
}

func (p *processTarget) stage(ctx context.Context, input scriptInput) (_ *scriptCandidate, returned error) {
	directory, err := os.MkdirTemp(p.state, "script-")
	if err != nil {
		return nil, err
	}
	defer func() {
		if returned != nil {
			returned = errors.Join(returned, os.RemoveAll(directory))
		}
	}()
	entry := filepath.Join(directory, filepath.Base(p.entry))
	if err := os.WriteFile(entry, input.data, 0o400); err != nil {
		return nil, err
	}
	args := []string{"--check", entry}
	if p.language == pythonRuntime {
		args = []string{"-c", "import sys; compile(open(sys.argv[1], 'rb').read(), sys.argv[1], 'exec')", entry}
	}
	command := exec.CommandContext(ctx, p.interpreter, args...)
	command.Dir, command.Stderr = p.directory, p.diagnostics
	if err := command.Run(); err != nil {
		return nil, fmt.Errorf("check author script: %w", err)
	}
	unit := framehost.UnitDeclaration{ID: processUnit, Profile: framehost.LocalProcess,
		Exports: []framehost.ExportDeclaration{{Name: p.export, Contract: p.contract.Ref()}}}
	plugin, err := framehost.Define(framehost.Definition{Revision: input.revision, Units: []framehost.Unit{{Declaration: unit}}})
	if err != nil {
		return nil, err
	}
	return &scriptCandidate{plugin: plugin, entry: entry}, nil
}

func (p *processTarget) current() *scriptCandidate {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.staged
}

func (p *processTarget) Program(_ context.Context, binding framehost.UnitBinding) (process.Program, error) {
	current := p.current()
	if current == nil || binding.Source.Release != current.plugin.Revision() {
		return process.Program{}, framehost.ErrStaleBinding
	}
	return process.Program{Command: filepath.Join(p.state, scriptLauncherFile), ExecutableDigest: p.launcherDigest, Args: []string{p.interpreter, current.entry}, Directory: p.directory}, nil
}

func (p *processTarget) query(ctx context.Context, host framehost.Host, unit framehost.UnitRef) (*value.JSON, error) {
	root := unit.Export(p.export, p.contract.Ref())
	plan, err := host.Plan(ctx, root)
	if err != nil {
		return nil, err
	}
	var result value.JSON
	err = host.WithUse(ctx, p.scope, plan, func(use framehost.Use) error {
		return framehost.BorrowExport(ctx, use, root, func(ctx context.Context, service frame.Service) error {
			var err error
			result, err = service.Invoke(ctx, p.probe)
			return err
		})
	})
	if err != nil {
		return nil, err
	}
	return &result, nil
}

func (d *development) reloadProcess(op *reloadOperation, input scriptInput) (reloadPhase, error) {
	p := d.process
	original := p.current()
	next := original
	if next == nil || next.plugin.Revision() != input.revision {
		var err error
		next, err = p.stage(d.owner, input)
		if err != nil {
			return buildFailed, err
		}
	}
	unit := framehost.UnitRef{ReleaseRef: framehost.ReleaseRef{InstallationID: installationID, Release: input.revision}, UnitID: processUnit}
	op.mu.Lock()
	op.view.Release = unit.Release
	op.mu.Unlock()
	originals, err := d.installCandidate(op, next.plugin)
	if err != nil {
		phase := commitPhase(err)
		if next != original && phase == commitFailed {
			err = errors.Join(err, os.RemoveAll(filepath.Dir(next.entry)))
		}
		return phase, err
	}
	phase := callable
	if next == original && slices.ContainsFunc(d.host.Observations(), func(observed framehost.InstanceObservation) bool {
		return observed.Source == unit && observed.State == framehost.Ready
	}) {
		phase = unchanged
	}
	var cleanupErr error
	if phase != unchanged {
		op.report(retiring)
		for _, id := range originals {
			if err := d.host.WaitInstanceRetired(d.owner, id); err != nil {
				return retirementFailed, errors.Join(frame.ErrUnconfirmedRelease, err)
			}
		}
		if next != original {
			p.mu.Lock()
			p.staged = next
			p.mu.Unlock()
			if original != nil {
				cleanupErr = os.RemoveAll(filepath.Dir(original.entry))
			}
		}
		op.report(preparing)
	}
	ctx, cancel := context.WithTimeout(d.owner, readinessTimeout)
	defer cancel()
	result, err := p.query(ctx, d.host, unit)
	if err != nil {
		return preparationFailed, errors.Join(err, cleanupErr)
	}
	op.mu.Lock()
	op.view.Result = result
	op.mu.Unlock()
	return phase, cleanupErr
}

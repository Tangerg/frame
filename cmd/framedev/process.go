package main

import (
	"cmp"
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

	"github.com/Tangerg/frame/internal/localfile"
	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/runtime/managed"
	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
	"github.com/Tangerg/frame/sdk/go/wire"
)

const (
	processCommand      = "process"
	nodeExecutable      = "node"
	processUnit         = "worker"
	scriptLauncher      = "#!/bin/sh\nexec \"$@\"\n"
	scriptLauncherFile  = "launch"
	readinessTimeout    = 10 * time.Second
	processCloseTimeout = 5 * time.Second
)

// processTarget runs one Node module as a process.
type processTarget struct {
	directory, state   string
	interpreter, entry string
	diagnostics        io.Writer
	toolchain          buildToolchain
	launcherDigest     framevalue.Digest
	export             string
	readiness          readiness
	scope              framehost.ScopeGrant
	supervisor         *managed.Supervisor

	mu     sync.Mutex
	staged *scriptCandidate
}

type scriptCandidate struct {
	plugin    *frame.Plugin
	entry     string
	directory *localfile.TemporaryDirectory
}

type scriptInput struct {
	data     []byte
	revision framevalue.Digest
}

func runProcess(args []string) error {
	flags := flag.NewFlagSet("framedev process", flag.ContinueOnError)
	author := flags.String("author", ".", "directory of the project")
	interpreter := flags.String("interpreter", nodeExecutable, "Node executable")
	entry := flags.String("entry", "", "module of the plugin, relative to the project")
	descriptor := flags.String("contract", "", "contract descriptor of the exported service, relative to the project")
	version := flags.String("contract-version", "1", "version of the contract")
	name := flags.String("export", "worker", "name of the export")
	method := flags.String("query", "", "query to run after each start")
	input := flags.String("input", "null", "JSON input of the query")
	requestedState := flags.String("state", "", "new directory in the project for the database and the staged module (default: a temporary one)")
	once := flags.Bool("once", false, "start, query and stop")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if flags.NArg() != 0 {
		return fmt.Errorf("framedev process takes only options, not the argument %q", flags.Arg(0))
	}
	if !filepath.IsLocal(*entry) || !filepath.IsLocal(*descriptor) {
		return errors.New("framedev process needs an -entry and a -contract, both relative to the project and inside it")
	}
	if err := cmp.Or(frame.ValidateName("-export", *name), frame.ValidateName("-query", *method)); err != nil {
		return err
	}
	if runtime.GOOS == "windows" {
		return errors.New("framedev process does not support Windows")
	}
	executable, err := processInterpreter(*interpreter)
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
	ready, err := newReadiness(filepath.Join(directory, *descriptor), *version, *method, *input)
	if err != nil {
		return err
	}
	p := &processTarget{
		directory:      directory,
		diagnostics:    os.Stderr,
		interpreter:    executable,
		entry:          filepath.Join(directory, *entry),
		launcherDigest: framevalue.Hash([]byte(scriptLauncher)),
		export:         *name,
		readiness:      ready,
	}
	runtimeVersion, err := toolVersion(executable, directory, p.diagnostics)
	if err != nil {
		return err
	}
	p.toolchain.Platform = runtime.GOOS + "/" + runtime.GOARCH
	p.toolchain.Node = runtimeVersion
	state, err := claimState(*requestedState, directory, ".frame-process-")
	if err != nil {
		return err
	}
	p.state = state.path
	d, observed, err := openDevelopment(p, p.state, p.diagnostics, p.toolchain)
	if err != nil {
		return state.release(err)
	}
	return runDevelopment(d, observed, *once, state)
}

func processInterpreter(requested string) (string, error) {
	executable, err := exec.LookPath(requested)
	if err != nil {
		return "", err
	}
	return filepath.Abs(executable)
}

// readiness is the query whose result shows that a new process works.
type readiness struct {
	contract frame.Contract[frame.Service]
	probe    frame.Invocation
}

func newReadiness(descriptorPath, version, method, input string) (readiness, error) {
	descriptor, err := localfile.ReadRegular(descriptorPath, maxAuthorInputBytes)
	if err != nil {
		return readiness{}, err
	}
	capability, err := frame.ParseCapability(descriptor)
	if err != nil {
		return readiness{}, err
	}
	contract, err := frame.NewPortableContract[frame.Service](version, capability)
	if err != nil {
		return readiness{}, err
	}
	data, err := framevalue.ParseJSON([]byte(input))
	if err != nil {
		return readiness{}, err
	}
	probe, err := frame.NewQueryInvocation(method, data)
	if err != nil {
		return readiness{}, err
	}
	query, found := capability.Method(method)
	if !found || query.Streaming() {
		return readiness{}, fmt.Errorf("%w: %s has no query %s that gives one result", frame.ErrContractMismatch, descriptorPath, method)
	}
	probe, err = query.AdmitInvocation(probe)
	if err != nil {
		return readiness{}, err
	}
	return readiness{contract: contract, probe: probe}, nil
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
	input := scriptInput{data: data, revision: framevalue.Hash(data)}
	return observedReload{revision: input.revision, run: func(d *development, op *reloadOperation) (reloadPhase, error) {
		return p.reload(d, op, input)
	}}, nil
}

func (p *processTarget) attach(host framehost.Host) (returned error) {
	ctx := context.Background()
	// The runner executes a copy of its command, and a copied interpreter may
	// not find its own libraries.
	if err := os.WriteFile(filepath.Join(p.state, scriptLauncherFile), []byte(scriptLauncher), 0o500); err != nil {
		return err
	}
	supervisor, err := managed.OpenLocal(os.Stderr)
	if err != nil {
		return err
	}
	defer func() {
		if returned != nil {
			returned = errors.Join(returned, supervisor.Close(ctx))
		}
	}()
	if err := host.Register(p.readiness.contract); err != nil {
		return err
	}
	driver, err := managed.New(managed.Config{Host: host, Supervisor: supervisor, Source: p, CloseTimeout: processCloseTimeout, MaxFrameBytes: wire.MaxFrameBytes()})
	if err != nil {
		return err
	}
	if err := host.RegisterDriver(driver); err != nil {
		return err
	}
	p.scope, err = host.Admission().OpenScope(ctx, "development:process")
	if err != nil {
		return err
	}
	p.supervisor = supervisor
	return nil
}

func (*processTarget) realms() []*realmProcess { return nil }

func (*processTarget) retire(context.Context) (bool, error) { return true, nil }

func (p *processTarget) release(ctx context.Context) (bool, error) {
	err := p.supervisor.Close(ctx)
	return err == nil, err
}

func (p *processTarget) stage(ctx context.Context, input scriptInput) (_ *scriptCandidate, returned error) {
	directory, err := localfile.NewTemporaryDirectory(p.state, "script-")
	if err != nil {
		return nil, err
	}
	defer func() {
		if returned != nil {
			returned = errors.Join(returned, directory.Remove())
		}
	}()
	entry := filepath.Join(directory.Path(), filepath.Base(p.entry))
	if err := os.WriteFile(entry, input.data, 0o400); err != nil {
		return nil, err
	}
	command := exec.CommandContext(ctx, p.interpreter, "--check", entry)
	command.Dir, command.Stderr = p.directory, p.diagnostics
	if err := command.Run(); err != nil {
		return nil, fmt.Errorf("%s --check %s: %w", p.interpreter, p.entry, err)
	}
	unit := frame.UnitDeclaration{
		ID:      processUnit,
		Profile: frame.LocalProcess,
		Exports: []frame.ExportDeclaration{{Name: p.export, Contract: p.readiness.contract.Ref()}},
	}
	plugin, err := frame.Define(frame.Definition{Revision: input.revision, Units: []frame.Unit{{Declaration: unit}}})
	if err != nil {
		return nil, err
	}
	return &scriptCandidate{plugin: plugin, entry: entry, directory: directory}, nil
}

func (p *processTarget) current() *scriptCandidate {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.staged
}

func (p *processTarget) Program(_ context.Context, binding framehost.UnitBinding) (managed.Program, error) {
	current := p.current()
	if current == nil || binding.Source.Release != current.plugin.Revision() {
		return managed.Program{}, fmt.Errorf("%w: the release %s is not the current version of %s", framehost.ErrStaleBinding, binding.Source.Release, p.entry)
	}
	return managed.Program{Command: filepath.Join(p.state, scriptLauncherFile), ExecutableDigest: p.launcherDigest, Args: []string{p.interpreter, current.entry}, Directory: p.directory}, nil
}

func (p *processTarget) query(ctx context.Context, host framehost.Host) (*framevalue.JSON, error) {
	installation, found := host.Installation(installationID)
	if !found {
		return nil, errNothingRuns
	}
	root := installation.Unit(processUnit).Export(p.export, p.readiness.contract.Ref())
	plan, err := host.Plan(ctx, framehost.PlanRequest{Roots: []frame.ExportRef{root}})
	if err != nil {
		return nil, err
	}
	var result framevalue.JSON
	err = host.WithUse(ctx, p.scope, plan, func(use framehost.Use) error {
		return framehost.BorrowExport(ctx, use, root, func(ctx context.Context, service frame.Service) error {
			var err error
			result, err = service.Invoke(ctx, p.readiness.probe)
			return err
		})
	})
	if err != nil {
		return nil, err
	}
	return &result, nil
}

func (p *processTarget) reload(d *development, op *reloadOperation, input scriptInput) (reloadPhase, error) {
	original := p.current()
	next := original
	if next == nil || next.plugin.Revision() != input.revision {
		var err error
		next, err = p.stage(d.owner, input)
		if err != nil {
			return buildFailed, err
		}
	}
	unit := frame.UnitRef{ReleaseRef: frame.ReleaseRef{InstallationID: installationID, Release: input.revision}, UnitID: processUnit}
	op.mu.Lock()
	op.view.Release = unit.Release
	op.mu.Unlock()
	originals, err := d.installCandidate(op, next.plugin)
	if err != nil {
		phase := commitPhase(err)
		if next != original && phase == commitFailed {
			err = errors.Join(err, next.directory.Remove())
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
				cleanupErr = original.directory.Remove()
			}
		}
		op.report(preparing)
	}
	ctx, cancel := context.WithTimeout(d.owner, readinessTimeout)
	defer cancel()
	result, err := p.query(ctx, d.host)
	if err != nil {
		return preparationFailed, errors.Join(err, cleanupErr)
	}
	op.mu.Lock()
	op.view.Result = result
	op.mu.Unlock()
	return phase, cleanupErr
}

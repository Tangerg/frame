// Package wasm runs units as WebAssembly guests inside the Host process.
package wasm

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"time"

	"github.com/Tangerg/frame/runtime/distribution"
	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/sdk/go"
	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"
)

const (
	Profile     frame.Profile = "wasm-transform"
	WASIProfile frame.Profile = "wasm-wasi-command"
)

const (
	memoryExport    = "memory"
	allocateExport  = "alloc"
	transformExport = "transform"
	maxMemoryPages  = 1 << 16
)

type Limits struct {
	ModuleBytes uint32
	MemoryPages uint32
	InputBytes  uint32
	OutputBytes uint32
	CallTimeout time.Duration
}

type Driver struct {
	store  distribution.Store
	limits Limits
	abi    guestABI
}

type guestABI struct {
	profile          frame.Profile
	features         api.CoreFeatures
	maxTableElements uint32
	bind             func(context.Context, wazero.Runtime, wazero.CompiledModule, uint32) (guestExecution, error)
}

func New(store distribution.Store, limits Limits) (*Driver, error) {
	return newDriver(store, limits, guestABI{profile: Profile, features: api.CoreFeaturesV1, bind: bindTransform})
}

type WASILimits struct {
	Limits
	TableElements uint32
}

// NewWASI runs WASI commands. Their standard error goes to stderr. Nil discards
// it.
func NewWASI(store distribution.Store, limits WASILimits, stderr *os.File) (*Driver, error) {
	if limits.TableElements == 0 {
		return nil, fmt.Errorf("%w: a WASI driver needs a positive TableElements", frame.ErrInvalid)
	}
	return newDriver(store, limits.Limits, guestABI{
		profile:          WASIProfile,
		features:         api.CoreFeaturesV2.SetEnabled(api.CoreFeatureReferenceTypes, false),
		maxTableElements: limits.TableElements,
		bind:             wasiGuest{stderr}.bind,
	})
}

func newDriver(store distribution.Store, limits Limits, abi guestABI) (*Driver, error) {
	if !store.Valid() || limits.ModuleBytes == 0 || limits.MemoryPages == 0 ||
		limits.MemoryPages > maxMemoryPages || limits.InputBytes == 0 ||
		limits.OutputBytes == 0 || limits.CallTimeout <= 0 {
		return nil, fmt.Errorf("%w: a WebAssembly driver needs a Store and positive limits, with at most %d memory pages", frame.ErrInvalid, maxMemoryPages)
	}
	return &Driver{store: store, limits: limits, abi: abi}, nil
}

func (d *Driver) Profile() frame.Profile { return d.abi.profile }

var _ distribution.ArchiveDriver = (*Driver)(nil)

func (*Driver) ValidateArchiveUnit(_ frame.ReleaseRef, unit distribution.Unit) error {
	if unit.Module == nil || len(unit.Module.Imports) != 0 ||
		len(unit.Variants) != 0 || len(unit.Resources) != 0 || len(unit.RequestedCapabilities) != 0 {
		return fmt.Errorf("%w: unit %s must have one module without imports, and no variants, resources or requested capabilities", frame.ErrInvalid, unit.ID)
	}
	return validateDeclaration(unit.Declaration())
}

func validateDeclaration(unit frame.UnitDeclaration) error {
	if len(unit.Imports) != 0 || len(unit.Exports) != 1 ||
		unit.Exports[0].Contract.Kind != frame.ServiceKind {
		return fmt.Errorf("%w: unit %s must export one service and import nothing", frame.ErrContractMismatch, unit.ID)
	}
	return unit.RequirePortable()
}

func (d *Driver) Prepare(ctx context.Context, setup framehost.Setup) ([]frame.ExportValue, error) {
	unit := setup.Unit()
	if err := validateDeclaration(unit); err != nil {
		return nil, err
	}
	export := unit.Exports[0]
	capability, err := setup.Capability(export.Contract)
	if err != nil {
		return nil, err
	}
	methods := capability.Methods()
	if len(methods) != 1 || methods[0].Kind() != frame.Query || methods[0].Streaming() || methods[0].Target() != "" {
		return nil, fmt.Errorf("%w: contract %s must have one unary query without a target", frame.ErrContractMismatch, export.Contract)
	}
	module, err := d.readModule(ctx, setup.Binding().Source)
	if err != nil {
		return nil, err
	}
	if err := d.admitModuleSections(module); err != nil {
		return nil, err
	}
	config := wazero.NewRuntimeConfigInterpreter().
		WithCoreFeatures(d.abi.features).
		WithMemoryLimitPages(d.limits.MemoryPages).
		WithCloseOnContextDone(true).
		WithDebugInfoEnabled(false)
	runtime := wazero.NewRuntimeWithConfig(ctx, config)
	if _, err := setup.Cleanup("wasm runtime", func() error { return runtime.Close(context.Background()) }); err != nil {
		return nil, errors.Join(err, runtime.Close(context.Background()))
	}
	compiled, err := runtime.CompileModule(ctx, module)
	if err != nil {
		return nil, fmt.Errorf("wasm: compile the module of unit %s: %w", unit.ID, err)
	}
	execute, err := d.abi.bind(ctx, runtime, compiled, d.limits.OutputBytes)
	if err != nil {
		return nil, err
	}
	guest, err := runtime.InstantiateModule(ctx, compiled, isolatedGuest())
	if err != nil {
		return nil, fmt.Errorf("%w: instantiate the module of unit %s: %w", frame.ErrContractMismatch, unit.ID, err)
	}
	if err := guest.Close(ctx); err != nil {
		return nil, err
	}
	service, err := execute.transport(d.limits.InputBytes, d.limits.CallTimeout).Bind(capability)
	if err != nil {
		return nil, err
	}
	return []frame.ExportValue{{ExportDeclaration: export, Value: service}}, nil
}

func (d *Driver) readModule(ctx context.Context, ref frame.UnitRef) (_ []byte, err error) {
	lease, err := d.store.Acquire(ctx, ref.Release)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, lease.Close()) }()
	manifest := lease.Snapshot().Manifest
	unit, found := manifest.Unit(ref.UnitID)
	if !found {
		return nil, fmt.Errorf("%w: the release has no unit %s", framehost.ErrUnavailable, ref.UnitID)
	}
	if err := d.ValidateArchiveUnit(ref.ReleaseRef, unit); err != nil {
		return nil, err
	}
	module, _ := manifest.Artifact(unit.Module.Entry)
	if module.Size > int64(d.limits.ModuleBytes) {
		return nil, fmt.Errorf("%w: module %s has %d bytes; the limit is %d", frame.ErrCapacity, module.Path, module.Size, d.limits.ModuleBytes)
	}
	return lease.Read(ctx, unit.Module.Entry)
}

func signatureMatches(fn api.FunctionDefinition, parameters []api.ValueType, results ...api.ValueType) bool {
	return fn != nil && slices.Equal(fn.ParamTypes(), parameters) && slices.Equal(fn.ResultTypes(), results)
}

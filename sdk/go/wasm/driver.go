package wasm

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/Tangerg/frame/sdk/go"
	"github.com/Tangerg/frame/sdk/go/distribution"
	framehost "github.com/Tangerg/frame/sdk/go/host"
	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"
)

const (
	Profile     framehost.Profile = "wasm-transform"
	WASIProfile framehost.Profile = "wasm-wasi-command"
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

// guestABI is what one profile admits from a guest: the core features it
// compiles, its function-table budget and the entry its query calls.
type guestABI struct {
	profile  framehost.Profile
	features api.CoreFeatures
	// tableElements bounds the one function table; zero forbids tables.
	tableElements uint32
	bind          func(context.Context, wazero.Runtime, wazero.CompiledModule, uint32) (guestExecution, error)
}

func New(store distribution.Store, limits Limits) (*Driver, error) {
	return newDriver(store, limits, guestABI{profile: Profile, features: api.CoreFeaturesV1, bind: bindTransform})
}

type WASILimits struct {
	Limits
	TableElements uint32
}

func NewWASI(store distribution.Store, limits WASILimits) (*Driver, error) {
	if limits.TableElements == 0 {
		return nil, fmt.Errorf("%w: wasi command requires a function table limit", frame.ErrInvalid)
	}
	return newDriver(store, limits.Limits, guestABI{
		profile: WASIProfile,
		// Go WASI needs bulk memory. Reference types would also permit guest
		// table growth outside the linear memory limit.
		features:      api.CoreFeaturesV2.SetEnabled(api.CoreFeatureReferenceTypes, false),
		tableElements: limits.TableElements,
		bind:          bindWASI,
	})
}

func newDriver(store distribution.Store, limits Limits, abi guestABI) (*Driver, error) {
	if !store.Valid() || limits.ModuleBytes == 0 || limits.MemoryPages == 0 ||
		limits.MemoryPages > maxMemoryPages || limits.InputBytes == 0 ||
		limits.OutputBytes == 0 || limits.CallTimeout <= 0 {
		return nil, fmt.Errorf("%w: wasm profile requires a store and positive module, memory, call and JSON limits", frame.ErrInvalid)
	}
	return &Driver{store: store, limits: limits, abi: abi}, nil
}

func (d *Driver) Profile() framehost.Profile { return d.abi.profile }

var _ distribution.ArchiveDriver = (*Driver)(nil)

func (*Driver) ValidateArchiveUnit(_ framehost.ReleaseRef, unit distribution.Unit) error {
	if unit.Module == nil || len(unit.Module.Imports) != 0 ||
		len(unit.Variants) != 0 || len(unit.Resources) != 0 || len(unit.RequestedCapabilities) != 0 {
		return fmt.Errorf("%w: wasm archive requires one self-contained module entry", frame.ErrInvalid)
	}
	return validateDeclaration(unit.Declaration())
}

func validateDeclaration(unit framehost.UnitDeclaration) error {
	if len(unit.Imports) != 0 || len(unit.Exports) != 1 ||
		unit.Exports[0].Contract.Kind != framehost.ServiceKind {
		return fmt.Errorf("%w: wasm profile requires one service export and no imports", frame.ErrContractMismatch)
	}
	return unit.RequirePortable()
}

func (d *Driver) Prepare(ctx context.Context, setup framehost.Setup) ([]framehost.ExportValue, error) {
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
		return nil, fmt.Errorf("%w: wasm profile requires one unary query with an implicit guest entry", frame.ErrContractMismatch)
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
		return nil, fmt.Errorf("wasm: compile approved module: %w", err)
	}
	execute, err := d.abi.bind(ctx, runtime, compiled, d.limits.OutputBytes)
	if err != nil {
		return nil, err
	}
	// Start sections are forbidden and no exported function runs here. Only
	// the runtime can prove that imports link and initial memory and tables fit.
	guest, err := runtime.InstantiateModule(ctx, compiled, isolatedGuest())
	if err != nil {
		return nil, fmt.Errorf("%w: instantiate approved module: %w", frame.ErrContractMismatch, err)
	}
	if err := guest.Close(ctx); err != nil {
		return nil, err
	}
	service := &guestQuery{method: methods[0], inputBytes: d.limits.InputBytes, timeout: d.limits.CallTimeout, execute: execute}
	return []framehost.ExportValue{{Name: export.Name, Contract: export.Contract, Value: service}}, nil
}

func (d *Driver) readModule(ctx context.Context, ref framehost.UnitRef) (_ []byte, err error) {
	lease, err := d.store.Acquire(ctx, ref.Release)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, lease.Close()) }()
	manifest := lease.Snapshot().Manifest
	unit, found := manifest.Unit(ref.UnitID)
	if !found {
		return nil, framehost.ErrUnavailable
	}
	if err := d.ValidateArchiveUnit(ref.ReleaseRef, unit); err != nil {
		return nil, err
	}
	module, _ := manifest.Artifact(unit.Module.Entry)
	if module.Size > int64(d.limits.ModuleBytes) {
		return nil, fmt.Errorf("%w: wasm module bytes", frame.ErrCapacity)
	}
	return lease.Read(ctx, unit.Module.Entry)
}

func signatureMatches(fn api.FunctionDefinition, parameters []api.ValueType, results ...api.ValueType) bool {
	return fn != nil && slices.Equal(fn.ParamTypes(), parameters) && slices.Equal(fn.ResultTypes(), results)
}

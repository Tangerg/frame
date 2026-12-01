package wasm

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/Tangerg/frame"
	"github.com/Tangerg/frame/distribution"
	framehost "github.com/Tangerg/frame/host"
	"github.com/Tangerg/frame/value"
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
	store         distribution.Store
	limits        Limits
	profile       framehost.Profile
	tableElements uint32
}

func New(store distribution.Store, limits Limits) (*Driver, error) {
	return newDriver(store, Profile, limits, 0)
}

type WASILimits struct {
	Limits
	TableElements uint32
}

func NewWASI(store distribution.Store, limits WASILimits) (*Driver, error) {
	if limits.TableElements == 0 {
		return nil, fmt.Errorf("%w: wasi command requires a function table limit", frame.ErrInvalid)
	}
	return newDriver(store, WASIProfile, limits.Limits, limits.TableElements)
}

func newDriver(store distribution.Store, profile framehost.Profile, limits Limits, tableElements uint32) (*Driver, error) {
	if !store.Valid() || limits.ModuleBytes == 0 || limits.MemoryPages == 0 ||
		limits.MemoryPages > maxMemoryPages || limits.InputBytes == 0 ||
		limits.OutputBytes == 0 || limits.CallTimeout <= 0 {
		return nil, fmt.Errorf("%w: wasm profile requires a store and positive module, memory, call and JSON limits", frame.ErrInvalid)
	}
	return &Driver{store: store, limits: limits, profile: profile, tableElements: tableElements}, nil
}

func (d *Driver) Profile() framehost.Profile { return d.profile }

func (d *Driver) ValidateArchiveUnit(ref framehost.UnitRef, unit distribution.Unit) error {
	if unit.ID != ref.UnitID || unit.Module == nil || len(unit.Module.Imports) != 0 ||
		len(unit.Variants) != 0 || len(unit.Resources) != 0 || len(unit.RequestedCapabilities) != 0 {
		return fmt.Errorf("%w: wasm archive requires one self-contained module entry", distribution.ErrInvalid)
	}
	return d.validateDeclaration(unit.Declaration())
}

func (d *Driver) validateDeclaration(unit framehost.UnitDeclaration) error {
	if unit.Profile != d.profile || len(unit.Imports) != 0 || len(unit.Exports) != 1 ||
		unit.Exports[0].Contract.Kind != framehost.ServiceKind {
		return fmt.Errorf("%w: wasm profile requires one service export and no imports", frame.ErrContractMismatch)
	}
	return unit.RequirePortable()
}

func (d *Driver) Prepare(ctx context.Context, setup framehost.Setup) ([]framehost.ExportValue, error) {
	if value.IsNil(ctx) || !setup.Valid() {
		return nil, frame.ErrInvalid
	}
	unit := setup.Unit()
	if err := d.validateDeclaration(unit); err != nil {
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
	features := api.CoreFeaturesV1
	if d.profile == WASIProfile {
		// Go WASI needs bulk memory. Reference types would also permit guest
		// table growth outside the linear memory limit.
		features = api.CoreFeaturesV2.SetEnabled(api.CoreFeatureReferenceTypes, false)
	}
	config := wazero.NewRuntimeConfigInterpreter().
		WithCoreFeatures(features).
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
	var execute guestExecution
	if d.profile == WASIProfile {
		execute, err = bindWASI(ctx, runtime, compiled, d.limits.OutputBytes)
	} else {
		execute, err = bindTransform(runtime, compiled, d.limits.OutputBytes)
	}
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
	index := slices.IndexFunc(manifest.Units, func(unit distribution.Unit) bool { return unit.ID == ref.UnitID })
	if index < 0 {
		return nil, framehost.ErrUnavailable
	}
	unit := manifest.Units[index]
	if err := d.ValidateArchiveUnit(ref, unit); err != nil {
		return nil, err
	}
	index = slices.IndexFunc(manifest.Artifacts, func(artifact distribution.Artifact) bool { return artifact.Path == unit.Module.Entry })
	if index < 0 {
		return nil, distribution.ErrInvalid
	}
	if manifest.Artifacts[index].Size > int64(d.limits.ModuleBytes) {
		return nil, fmt.Errorf("%w: wasm module bytes", frame.ErrCapacity)
	}
	return lease.Read(ctx, unit.Module.Entry)
}

func signatureMatches(fn api.FunctionDefinition, parameters []api.ValueType, results ...api.ValueType) bool {
	return fn != nil && slices.Equal(fn.ParamTypes(), parameters) && slices.Equal(fn.ResultTypes(), results)
}

package host

import (
	"context"
	"errors"
	"fmt"

	"github.com/Tangerg/frame/internal/operation"
	"github.com/Tangerg/frame/sdk/go"
	"github.com/samber/lo"
)

type unitPreparation struct {
	outcome *operation.Completion[struct{}]
	reads   []bindingRead
	grant   ScopeGrant
	work    frame.Work
}

func (p *unitPreparation) pending() bool { return !p.outcome.Completed() }

func newUnitPreparation(lifetime frame.Lifetime, source frame.UnitRef, reads []bindingRead, grant ScopeGrant) (unitPreparation, error) {
	work, err := lifetime.Enter(lifetime.Context())
	if err != nil {
		return unitPreparation{}, err
	}
	return unitPreparation{
		outcome: operation.NewCompletion[struct{}](),
		reads:   lo.Filter(reads, func(read bindingRead, _ int) bool { return read.unit == source }),
		grant:   grant,
		work:    work,
	}, nil
}

func (p *unitPreparation) complete(failure error) {
	p.reads = nil
	p.grant = ScopeGrant{}
	p.work.Finish()
	p.work = frame.Work{}
	p.outcome.Complete(struct{}{}, failure)
}

func (i *unitInstance) prepare() {
	err := frame.ErrCallbackExited
	defer func() {
		if recovered := recover(); recovered != nil {
			err = frame.CallbackPanicError("preparation", recovered)
		}
		if err != nil {
			i.failPreparation(err)
		}
	}()
	err = i.prepareUnit()
}

func (i *unitInstance) prepareUnit() error {
	h := i.host
	work := i.preparation.work
	ctx := work.Context()
	for _, hold := range i.providerHolds {
		if _, err := hold.instance.preparation.outcome.Wait(ctx); err != nil {
			return err
		}
	}
	setup := Setup{&setupCall{host: h, instance: i, work: work}}
	var run prepareFunc
	err := h.admission.Admit(ctx, func(context.Context) error {
		h.mu.Lock()
		defer h.mu.Unlock()
		err := i.validateCurrentLocked()
		if err == nil {
			run, err = i.setupFuncLocked()
		}
		if err == nil {
			setup.imports, err = i.importsLocked()
		}
		return err
	})
	if err != nil {
		return err
	}
	exports, activate, err := invokeSetup(ctx, run, setup)
	if err := callbackFailure(ctx, err); err != nil {
		return err
	}
	return i.publishPrepared(ctx, exports, activate)
}

type prepareFunc func(context.Context, Setup) ([]frame.ExportValue, error)

func (i *unitInstance) setupFuncLocked() (prepareFunc, error) {
	if i.unit.Profile == frame.NativeGo {
		setup := i.native
		return func(ctx context.Context, call Setup) ([]frame.ExportValue, error) { return setup(ctx, call) }, nil
	}
	driver := i.host.drivers[i.unit.Profile].Driver
	if driver == nil {
		return nil, fmt.Errorf("%w: no driver for profile %s", ErrUnavailable, i.unit.Profile)
	}
	return driver.Prepare, nil
}

func (i *unitInstance) importsLocked() (map[string][]frame.BoundValue, error) {
	imports := make(map[string][]frame.BoundValue, len(i.binding.Imports))
	for _, requirement := range i.binding.Imports {
		values := make([]frame.BoundValue, 0, len(requirement.Providers))
		for _, source := range requirement.Providers {
			if source.UnitRef == i.binding.Source {
				values = append(values, frame.BoundValue{Source: source, Local: true})
				continue
			}
			export, err := i.providerExportLocked(source)
			if err != nil {
				return nil, err
			}
			values = append(values, frame.BoundValue{Source: source, Value: export.prepared.value})
		}
		imports[requirement.Slot] = values
	}
	return imports, nil
}

func (i *unitInstance) providerExportLocked(source frame.ExportRef) (*publication, error) {
	for _, hold := range i.providerHolds {
		provider := hold.instance
		if provider.binding.Source == source.UnitRef {
			return i.host.catalog.bound(provider, source)
		}
	}
	return nil, fmt.Errorf("%w: unit %s holds no instance of its provider %s", frame.ErrContractMismatch, i.binding.Source, source.UnitRef)
}

func (i *unitInstance) publishPrepared(ctx context.Context, exports []frame.ExportValue, activate func(context.Context) error) error {
	h := i.host
	publications, err := h.prepareSetupExports(ctx, i, exports)
	if err != nil {
		return err
	}
	if activate != nil {
		if err := i.validateCurrent(ctx); err != nil {
			return err
		}
		if err := callbackFailure(ctx, activate(ctx)); err != nil {
			return err
		}
	}
	return h.admission.Admit(ctx, func(context.Context) error {
		h.mu.Lock()
		defer h.mu.Unlock()
		return i.publishSetupLocked(publications)
	})
}

func (i *unitInstance) endPreparation() {
	h := i.host
	h.mu.Lock()
	defer h.mu.Unlock()
	if i.preparation.pending() {
		i.beginRetireLocked()
	}
}

func (i *unitInstance) failPreparation(err error) {
	h := i.host
	h.mu.Lock()
	i.preparation.complete(err)
	i.beginRetireLocked()
	h.mu.Unlock()
}

func (i *unitInstance) publishSetupLocked(publications []*publication) error {
	if err := i.validateCurrentLocked(); err != nil {
		return err
	}
	if err := i.host.catalog.publishSetup(publications); err != nil {
		return err
	}
	i.preparation.complete(nil)
	return nil
}

func callbackFailure(ctx context.Context, err error) error {
	if ctx.Err() == nil || errors.Is(err, context.Cause(ctx)) {
		return err
	}
	return errors.Join(err, context.Cause(ctx))
}

func invokeSetup(ctx context.Context, setup prepareFunc, value Setup) (exports []frame.ExportValue, activate func(context.Context) error, err error) {
	call := value.setupCall
	defer func() {
		activate = call.finishActivationRegistration()
	}()
	exports, err = setup(ctx, value)
	return exports, activate, err
}

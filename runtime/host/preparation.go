package host

import (
	"context"

	"github.com/Tangerg/frame/sdk/go"
	"github.com/samber/lo"
)

type preparationStatus uint8

const (
	preparationPending preparationStatus = iota
	preparationReady
	preparationFailed
)

// Readiness commits with catalog membership. Pending candidate reads end at
// that same conclusion; completed instances rely on their original holds.
// Reserving the original interval before start claims protects the capacity
// needed to execute preparation. Its conclusion also ends an abandoned plan.
// The channel only wakes waiters and cannot authorize serving.
type unitPreparation struct {
	status    preparationStatus
	failure   error
	reads     []bindingRead
	grant     ScopeGrant
	stopGrant func()
	work      frame.Work
	done      chan struct{}
}

func newUnitPreparation(lifetime frame.Lifetime, source frame.UnitRef, reads []bindingRead, grant ScopeGrant) (unitPreparation, error) {
	ctx := lifetime.Context()
	var stopGrant func()
	if grant.Valid() {
		scoped, cancel := context.WithCancelCause(ctx)
		stop := context.AfterFunc(grant.context, func() { cancel(ErrFenced) })
		stopGrant = func() {
			stop()
			cancel(frame.ErrClosed)
		}
		ctx = scoped
	}
	work, err := lifetime.Enter(ctx)
	if err != nil {
		if stopGrant != nil {
			stopGrant()
		}
		return unitPreparation{}, err
	}
	preparation := unitPreparation{status: preparationPending, grant: grant, stopGrant: stopGrant, work: work, done: make(chan struct{})}
	preparation.reads = lo.Filter(reads, func(read bindingRead, _ int) bool { return read.unit == source })
	return preparation, nil
}

func (p *unitPreparation) complete(failure error) {
	if p.status != preparationPending {
		panic("host: preparation already completed")
	}
	p.reads = nil
	p.grant = ScopeGrant{}
	if p.stopGrant != nil {
		p.stopGrant()
		p.stopGrant = nil
	}
	p.failure = failure
	if failure == nil {
		p.status = preparationReady
	} else {
		p.status = preparationFailed
	}
	p.work.Finish()
	p.work = frame.Work{}
	close(p.done)
}

// The original preparation concludes before its result becomes visible, even
// when a codec, driver or activation callback abandons the worker.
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
	for _, hold := range i.providerHolds {
		provider := hold.instance
		if _, err := frame.AwaitCompletion(work.Context(), provider.preparation.done); err != nil {
			return err
		}
		h.mu.Lock()
		err := provider.validateServingLocked()
		h.mu.Unlock()
		if err != nil {
			return err
		}
	}
	setup := Setup{&setupCall{host: h, instance: i, work: work}}
	h.mu.Lock()
	run, err := i.setupFuncLocked()
	if err == nil {
		setup.imports, err = i.bindImportsLocked()
	}
	h.mu.Unlock()
	if err != nil {
		return err
	}
	if err := i.validateCurrent(work.Context()); err != nil {
		return err
	}
	exports, activate, err := invokeSetup(work.Context(), run, setup)
	if err == nil {
		err = frame.ContextError(work.Context())
	}
	if err != nil {
		return err
	}
	return i.publishPrepared(work.Context(), exports, activate)
}

type prepareFunc func(context.Context, Setup) ([]frame.ExportValue, error)

// setupFuncLocked returns the native setup or the registered driver for the
// unit's profile. A driver never chooses another implementation.
func (i *unitInstance) setupFuncLocked() (prepareFunc, error) {
	if i.unit.Profile == frame.NativeGo {
		setup := i.native
		return func(ctx context.Context, call Setup) ([]frame.ExportValue, error) { return setup(ctx, call) }, nil
	}
	driver := i.host.drivers[i.unit.Profile].Driver
	if driver == nil {
		return nil, ErrUnavailable
	}
	return driver.Prepare, nil
}

func (i *unitInstance) bindImportsLocked() (map[string][]frame.BoundValue, error) {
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
			values = append(values, frame.BoundValue{Source: source, Value: export.value})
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
	return nil, frame.ErrContractMismatch
}

func (i *unitInstance) validateImportsLocked() error {
	for _, requirement := range i.binding.Imports {
		for _, source := range requirement.Providers {
			if source.UnitRef == i.binding.Source {
				continue
			}
			if _, err := i.providerExportLocked(source); err != nil {
				return err
			}
		}
	}
	return nil
}

func (i *unitInstance) publishPrepared(ctx context.Context, exports []frame.ExportValue, activate func(context.Context) error) error {
	h := i.host
	publications, err := h.prepareSetupExports(ctx, i, exports)
	if err != nil {
		return err
	}
	if activate != nil {
		err = i.validateCurrent(ctx)
		if err == nil {
			err = activate(ctx)
		}
		if err != nil {
			return err
		}
	}
	return h.admission.Admit(ctx, func(context.Context) error {
		h.mu.Lock()
		defer h.mu.Unlock()
		return i.publishSetupLocked(publications)
	})
}

func (i *unitInstance) failPreparation(err error) {
	h := i.host
	h.mu.Lock()
	i.preparation.complete(err)
	i.beginRetireLocked()
	h.mu.Unlock()
}

func (i *unitInstance) publishSetupLocked(publications []*publication) error {
	if i.preparation.status != preparationPending {
		return ErrStaleBinding
	}
	if err := i.validateCurrentLocked(); err != nil {
		return err
	}
	for _, hold := range i.providerHolds {
		provider := hold.instance
		if !provider.isCurrentLocked() || provider.preparation.status != preparationReady {
			return ErrStaleBinding
		}
	}
	if err := i.host.catalog.publishSetup(publications); err != nil {
		return err
	}
	i.preparation.complete(nil)
	return nil
}

func invokeSetup(ctx context.Context, setup prepareFunc, value Setup) (exports []frame.ExportValue, activate func(context.Context) error, err error) {
	call := value.setupCall
	defer func() {
		activate = call.finishActivationRegistration()
	}()
	exports, err = setup(ctx, value)
	return exports, activate, err
}

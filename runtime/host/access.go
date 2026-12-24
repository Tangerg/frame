package host

import (
	"context"
	"fmt"
	"reflect"
	"sync"

	"github.com/Tangerg/frame/sdk/go"
)

// Access lends the selected members to one callback. Their values must not be
// used after it returns.
type Access struct{ interval *accessInterval }

type accessInterval struct {
	mu      sync.Mutex
	use     *useBorrow
	ctx     context.Context
	readers sync.WaitGroup
}

type Member[M, V any] struct {
	Source   frame.ExportRef
	Metadata M
	Value    V
}

func (a Access) Valid() bool { return a.interval != nil }

func (a Access) Context() context.Context {
	if a.interval == nil {
		return nil
	}
	return a.interval.ctx
}

func (a *accessInterval) close() {
	a.mu.Lock()
	a.use = nil
	a.mu.Unlock()
	a.readers.Wait()
}

func (h *hostState) With(ctx context.Context, grant ScopeGrant, plan BindingPlan, call func(Access) error) error {
	if call == nil {
		return errNoCallback
	}
	return h.WithUse(ctx, grant, plan, func(use Use) error {
		work, err := use.Enter(ctx)
		if err != nil {
			return err
		}
		defer work.Finish()
		interval := &accessInterval{use: use.borrow, ctx: work.Context()}
		defer interval.close()
		return call(Access{interval: interval})
	})
}

func (s Selection[M, V]) publications(use *useBorrow) ([]*publication, error) {
	start, ok := use.index.bySelection[s.value.rule]
	if !ok {
		return nil, fmt.Errorf("%w: the use was not acquired with this selection", frame.ErrContractMismatch)
	}
	return use.members[start : start+s.value.rule.Count], nil
}

func exportedValue[V any](member *publication) (V, error) {
	value, ok := member.prepared.value.(V)
	if !ok {
		return value, fmt.Errorf("%w: export %s is a %T, not a %s", frame.ErrContractMismatch, member.source, member.prepared.value, reflect.TypeFor[V]())
	}
	return value, nil
}

var errAccessEnded = fmt.Errorf("%w: the callback that got the Access has returned", frame.ErrClosed)

func (s Selection[M, V]) Members(access Access) ([]Member[M, V], error) {
	interval := access.interval
	if interval == nil {
		return nil, fmt.Errorf("%w: the Access is empty", frame.ErrInvalid)
	}
	interval.mu.Lock()
	use := interval.use
	if use == nil {
		interval.mu.Unlock()
		return nil, errAccessEnded
	}
	interval.readers.Add(1)
	interval.mu.Unlock()
	defer interval.readers.Done()
	selected, err := s.publications(use)
	if err != nil {
		return nil, err
	}
	members := make([]Member[M, V], len(selected))
	for n, publisher := range selected {
		value, err := exportedValue[V](publisher)
		if err != nil {
			return nil, err
		}
		members[n].Source = publisher.source
		members[n].Value = value
		metadata, err := readMetadata[M](publisher.metadata)
		if err != nil {
			return nil, err
		}
		members[n].Metadata = metadata
	}
	interval.mu.Lock()
	defer interval.mu.Unlock()
	if interval.use == nil {
		return nil, errAccessEnded
	}
	return members, nil
}

func (s Selection[M, V]) One(access Access) (Member[M, V], error) {
	members, err := s.Members(access)
	if err != nil {
		return Member[M, V]{}, err
	}
	switch len(members) {
	case 0:
		return Member[M, V]{}, fmt.Errorf("%w: the selection is empty", ErrUnavailable)
	case 1:
		return members[0], nil
	default:
		return Member[M, V]{}, fmt.Errorf("%w: the selection has %d members", ErrAmbiguous, len(members))
	}
}

// Borrow passes the selected values to call. Members also decodes their
// metadata.
func Borrow[M, V any](ctx context.Context, use Use, selection Selection[M, V], call func(context.Context, []V) error) error {
	if call == nil {
		return errNoCallback
	}
	work, err := use.Enter(ctx)
	if err != nil {
		return err
	}
	defer work.Finish()
	selected, err := selection.publications(use.borrow)
	if err != nil {
		return err
	}
	values := make([]V, len(selected))
	for i, member := range selected {
		if values[i], err = exportedValue[V](member); err != nil {
			return err
		}
	}
	return call(work.Context(), values)
}

func BorrowExport[V any](ctx context.Context, use Use, source frame.ExportRef, call func(context.Context, V) error) error {
	if call == nil {
		return errNoCallback
	}
	work, err := use.Enter(ctx)
	if err != nil {
		return err
	}
	defer work.Finish()
	member := use.borrow.publication(source)
	if member == nil {
		return fmt.Errorf("%w: the use does not include export %s", frame.ErrContractMismatch, source)
	}
	value, err := exportedValue[V](member)
	if err != nil {
		return err
	}
	return call(work.Context(), value)
}

// WithUse acquires plan for one callback and closes the Use before it returns.
// The error also reports a failed close.
func (h *hostState) WithUse(ctx context.Context, grant ScopeGrant, plan BindingPlan, call func(Use) error) (err error) {
	if h == nil || !plan.Valid() || call == nil {
		return fmt.Errorf("%w: WithUse needs a Host, a BindingPlan and a callback", frame.ErrInvalid)
	}
	owner := frame.NewLifetime(context.WithoutCancel(ctx))
	causes := owner.ObserveCloseCauses()
	defer func() {
		_, closeErr := owner.Close(context.Background())
		err = causes.Join(err, closeErr)
	}()
	use, err := h.Acquire(ctx, plan, UseConfig{Owner: owner, Scope: grant})
	if err != nil {
		return err
	}
	return call(use)
}

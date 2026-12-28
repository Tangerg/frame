package host

import (
	"context"
	"fmt"
	"slices"
	"sync/atomic"

	"github.com/Tangerg/frame/sdk/go"
)

type Change struct {
	Contract frame.ContractRef
	Revision uint64
}

// Watch is a subscription to the changes of some points. Copies share it:
// closing one closes them all.
type Watch struct{ subscription *catalogWatch }

type catalogWatch struct {
	host      atomic.Pointer[hostState]
	contracts []frame.ContractRef
	changes   chan Change
	reason    error
	stop      func() bool
	resource  frame.ResourceHandle
}

const watchResourceName = "contract watch"

// Watch returns a Snapshot and reports every later change to its points. When
// the consumer falls behind, the stream closes and Err returns
// ErrResyncRequired.
func (h *hostState) Watch(ctx context.Context, realm RealmID, points ...frame.ContractRef) (Snapshot, Watch, error) {
	var snapshot Snapshot
	var watch *catalogWatch
	err := h.admission.Admit(ctx, func(context.Context) error {
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.lifetime.IsClosing() {
			return errHostClosed
		}
		if len(h.catalog.watches) >= h.limits.MaxWatches {
			return fmt.Errorf("%w: MaxWatches is %d", frame.ErrCapacity, h.limits.MaxWatches)
		}
		var err error
		snapshot, err = h.snapshotLocked(realm, points)
		if err != nil {
			return err
		}
		watch = &catalogWatch{contracts: slices.Clone(points), changes: make(chan Change, h.limits.WatchBuffer)}
		watch.host.Store(h)
		resource, err := h.lifetime.Own(frame.Resource{
			Name:   watchResourceName,
			Cancel: watch.close,
			Close: func(context.Context) (frame.ReleaseState, error) {
				watch.close(context.Cause(h.lifetime.Context()))
				return frame.ResourceReleased, nil
			},
		})
		if err != nil {
			watch.host.Store(nil)
			return err
		}
		watch.resource = resource
		watch.stop = context.AfterFunc(ctx, func() { watch.close(nil) })
		h.catalog.subscribe(watch)
		return nil
	})
	if err != nil {
		return Snapshot{}, Watch{}, err
	}
	return snapshot, Watch{subscription: watch}, nil
}

func (c *catalog) subscribe(watch *catalogWatch) {
	c.watches[watch] = struct{}{}
	for _, contract := range watch.contracts {
		c.subscribers.put(contract, watch, struct{}{})
	}
}

func (c *catalog) unsubscribe(watch *catalogWatch) {
	delete(c.watches, watch)
	for _, contract := range watch.contracts {
		c.subscribers.remove(contract, watch)
	}
}

func (c *catalog) notify(contract frame.ContractRef, revision uint64) {
	change := Change{Contract: contract, Revision: revision}
	for watch := range c.subscribers[contract] {
		watch.deliverLocked(change)
	}
}

func (w Watch) Valid() bool { return w.subscription != nil }

func (w Watch) Changes() <-chan Change {
	if w.subscription == nil {
		return nil
	}
	return w.subscription.changes
}

func (w Watch) Close() {
	if w.subscription != nil {
		w.subscription.close(nil)
	}
}

// Err is nil while the stream is open and after the consumer closed it.
// Otherwise it says why the stream ended.
func (w Watch) Err() error {
	if w.subscription == nil {
		return fmt.Errorf("%w: the Watch is empty", frame.ErrInvalid)
	}
	if w.subscription.host.Load() != nil {
		return nil
	}
	return w.subscription.reason
}

func (w *catalogWatch) close(err error) {
	host := w.host.Load()
	if host == nil {
		return
	}
	host.mu.Lock()
	w.closeLocked(err)
	host.mu.Unlock()
}

func (w *catalogWatch) deliverLocked(change Change) {
	select {
	case w.changes <- change:
	default:
		w.closeLocked(ErrResyncRequired)
	}
}

func (w *catalogWatch) closeLocked(err error) {
	host := w.host.Load()
	if host == nil {
		return
	}
	w.reason = err
	w.host.Store(nil)
	close(w.changes)
	host.catalog.unsubscribe(w)
	w.stop()
	w.stop = nil
	w.contracts = nil
	_ = w.resource.ConfirmReleased(nil)
	w.resource = frame.ResourceHandle{}
}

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

// Copies of a Watch share one subscription; closing any handle releases that
// subscription's capacity and cannot close a later Watch.
type Watch struct{ subscription *catalogWatch }

// The subscription, rather than a caller-owned handle, belongs to the catalog
// and Lifetime. Its host is cleared exactly once, under Host.mu.
type catalogWatch struct {
	host      atomic.Pointer[hostState]
	contracts []frame.ContractRef
	changes   chan Change
	// Detaching the host publishes the final reason to all copied handles.
	reason   error
	stop     func() bool
	resource frame.ResourceHandle
}

const watchResourceName = "contract watch"

// Watch atomically registers observation and captures its initial view. A gap
// closes the stream and Err reports ErrResyncRequired; no revision is dropped
// silently.
func (h *hostState) Watch(ctx context.Context, points ...frame.ContractRef) (Snapshot, Watch, error) {
	var snapshot Snapshot
	var watch *catalogWatch
	err := h.admission.Admit(ctx, func(context.Context) error {
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.lifetime.IsClosing() {
			return frame.ErrClosed
		}
		if h.catalog.activeWatches >= h.limits.MaxWatches {
			return fmt.Errorf("%w: active watches", frame.ErrCapacity)
		}
		var err error
		snapshot, err = h.snapshotLocked("", points)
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
		h.catalog.subscribe(watch)
		return nil
	})
	if err != nil {
		return Snapshot{}, Watch{}, err
	}
	stop := context.AfterFunc(ctx, func() { watch.close(nil) })
	h.mu.Lock()
	if watch.host.Load() == nil {
		h.mu.Unlock()
		stop()
	} else {
		watch.stop = stop
		h.mu.Unlock()
	}
	return snapshot, Watch{subscription: watch}, nil
}

func (c *catalog) subscribe(watch *catalogWatch) {
	c.activeWatches++
	for _, contract := range watch.contracts {
		subscribers := c.subscribers[contract]
		if subscribers == nil {
			subscribers = make(map[*catalogWatch]struct{})
			c.subscribers[contract] = subscribers
		}
		subscribers[watch] = struct{}{}
	}
}

func (c *catalog) unsubscribe(watch *catalogWatch) {
	c.activeWatches--
	for _, contract := range watch.contracts {
		subscribers := c.subscribers[contract]
		delete(subscribers, watch)
		if len(subscribers) == 0 {
			delete(c.subscribers, contract)
		}
	}
}

func (c *catalog) notify(contract frame.ContractRef, revision uint64) {
	change := Change{Contract: contract, Revision: revision}
	for watch := range c.subscribers[contract] {
		watch.deliverLocked(change)
	}
}

// Valid reports whether the handle names a subscription; the zero Watch does not.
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

// Err reports why a closed stream ended: ErrResyncRequired after a missed
// revision, the Host's close cause, or nil when its consumer closed it. It is
// nil while the stream is open.
func (w Watch) Err() error {
	if w.subscription == nil {
		return frame.ErrInvalid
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

// deliverLocked never blocks the catalog: a full buffer ends the stream.
func (w *catalogWatch) deliverLocked(change Change) {
	select {
	case w.changes <- change:
	default:
		w.closeLocked(ErrResyncRequired)
	}
}

// Buffered revisions remain readable after the subscription ends.
func (w *catalogWatch) closeLocked(err error) {
	host := w.host.Load()
	if host == nil {
		return
	}
	w.reason = err
	w.host.Store(nil)
	close(w.changes)
	host.catalog.unsubscribe(w)
	if w.stop != nil {
		w.stop()
		w.stop = nil
	}
	w.contracts = nil
	_ = w.resource.ConfirmReleased(nil)
	w.resource = frame.ResourceHandle{}
}

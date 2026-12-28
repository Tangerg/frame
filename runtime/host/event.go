package host

import (
	"context"
	"errors"
	"fmt"
	"reflect"

	"github.com/Tangerg/frame/sdk/go"
)

// EventRoute permits events between two objects of admitted Uses. Closing
// either Use ends it.
type EventRoute struct{ route *eventRoute }

func (r EventRoute) Valid() bool { return r.route != nil }

func (r EventRoute) Source() frame.ExportRef {
	if r.route == nil {
		return frame.ExportRef{}
	}
	return r.route.source
}

func (r EventRoute) Receiver() frame.ExportRef {
	if r.route == nil {
		return frame.ExportRef{}
	}
	return r.route.receiver
}

type eventRoute struct {
	source, receiver       frame.ExportRef
	sourceUse, receiverUse *useBorrow
	resources              []frame.ResourceHandle
}

const eventRouteResource = "event route"

func (r *eventRoute) participants() []*useBorrow {
	if r.sourceUse == r.receiverUse {
		return []*useBorrow{r.sourceUse}
	}
	return []*useBorrow{r.sourceUse, r.receiverUse}
}

func (r *eventRoute) releaseResourcesLocked() {
	for _, resource := range r.resources {
		_ = resource.ConfirmReleased(nil)
	}
	r.resources = nil
}

func (h *hostState) NewEventRoute(ctx context.Context, sourceUse, receiverUse Use, source, receiver frame.ExportRef) (EventRoute, error) {
	if !h.useDomain.Owns(sourceUse.Lifetime()) || !h.useDomain.Owns(receiverUse.Lifetime()) {
		return EventRoute{}, errNoUse
	}
	if source.Contract.Kind != frame.EventKind || source.Contract != receiver.Contract {
		return EventRoute{}, fmt.Errorf("%w: an event route needs two exports of the same event", frame.ErrContractMismatch)
	}
	route := &eventRoute{source: source, receiver: receiver, sourceUse: sourceUse.borrow, receiverUse: receiverUse.borrow}
	err := h.admission.Admit(ctx, func(context.Context) error {
		h.mu.Lock()
		defer h.mu.Unlock()
		if err := h.admitRouteLocked(route); err != nil {
			return err
		}
		return h.ownRouteLocked(route)
	})
	if err != nil {
		return EventRoute{}, err
	}
	return EventRoute{route: route}, nil
}

func (h *hostState) admitRouteLocked(route *eventRoute) error {
	if err := h.validateRouteUsesLocked(route); err != nil {
		return err
	}
	if route.sourceUse.publication(route.source) == nil || route.receiverUse.publication(route.receiver) == nil {
		return fmt.Errorf("%w: an export of the event route is not in its use", frame.ErrContractMismatch)
	}
	if route.sourceUse.realm != route.receiverUse.realm && route.source.Contract.Mode == frame.NativeMode {
		return fmt.Errorf("%w: the native event %s cannot leave its realm", frame.ErrContractMismatch, route.source.Contract)
	}
	if len(h.routes) >= h.limits.MaxEventRoutes {
		return fmt.Errorf("%w: MaxEventRoutes is %d", frame.ErrCapacity, h.limits.MaxEventRoutes)
	}
	return nil
}

func (h *hostState) ownRouteLocked(route *eventRoute) error {
	resource := frame.Resource{Name: eventRouteResource, Close: func(context.Context) (frame.ReleaseState, error) {
		h.releaseEventRoute(route)
		return frame.ResourceReleased, nil
	}}
	for _, participant := range route.participants() {
		owned, err := participant.lifetime.Own(resource)
		if err != nil {
			route.releaseResourcesLocked()
			return err
		}
		route.resources = append(route.resources, owned)
	}
	h.routes[route] = struct{}{}
	return nil
}

func (h *hostState) releaseEventRoute(route *eventRoute) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.routes, route)
	route.releaseResourcesLocked()
}

func (h *hostState) validateRouteUsesLocked(route *eventRoute) error {
	for _, participant := range route.participants() {
		if err := h.validateUseLocked(participant); err != nil {
			return err
		}
	}
	return nil
}

func (h *hostState) liveRouteLocked(token EventRoute) (*eventRoute, error) {
	if token.route == nil {
		return nil, fmt.Errorf("%w: the EventRoute is empty", frame.ErrInvalid)
	}
	if _, live := h.routes[token.route]; !live {
		return nil, fmt.Errorf("%w: the event route", frame.ErrClosed)
	}
	return token.route, h.validateRouteUsesLocked(token.route)
}

func (h *hostState) ValidateEventRoute(ctx context.Context, route EventRoute) error {
	if err := frame.ContextError(ctx); err != nil {
		return err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	_, err := h.liveRouteLocked(route)
	return err
}

// DeliverEvent holds no lock while receive runs, so receive may call the Host.
// It also fails when one of the Uses ended before receive returned.
func DeliverEvent[T any](ctx context.Context, host Host, route EventRoute, event frame.Event[T], payload T, receive func(context.Context, T) error) error {
	if !host.Valid() || !route.Valid() || event.Ref() == (frame.ContractRef{}) || receive == nil {
		return fmt.Errorf("%w: DeliverEvent needs a Host, an EventRoute, an Event and a callback", frame.ErrInvalid)
	}
	if route.Source().Contract != event.Ref() {
		return fmt.Errorf("%w: the route carries %s, not %s", frame.ErrContractMismatch, route.Source().Contract, event.Ref())
	}
	delivery, err := host.enterRoute(ctx, route, event.Ref(), reflect.TypeFor[T]())
	if err != nil {
		return err
	}
	defer delivery.finish()
	if err := delivery.check(); err != nil {
		return err
	}
	return errors.Join(receive(delivery.ctx, payload), delivery.check())
}

type eventDelivery struct {
	participations []eventParticipation
	ctx            context.Context
	cancel         context.CancelCauseFunc
	stops          []func() bool
}

type eventParticipation struct {
	use      *useBorrow
	interval frame.Work
}

func (d *eventDelivery) check() error {
	for _, participation := range d.participations {
		if err := frame.ContextError(participation.interval.Context()); err != nil {
			d.cancel(context.Cause(participation.interval.Context()))
			return err
		}
		if err := participation.use.validate(); err != nil {
			d.cancel(err)
			return err
		}
	}
	return nil
}

func (d *eventDelivery) finish() {
	for _, stop := range d.stops {
		stop()
	}
	if d.cancel != nil {
		d.cancel(frame.ErrClosed)
	}
	for _, participation := range d.participations {
		participation.interval.Finish()
	}
}

func (h *hostState) enterRoute(ctx context.Context, token EventRoute, event frame.ContractRef, payloadType reflect.Type) (*eventDelivery, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if admitted := h.contracts.lookup(event); admitted == nil || admitted.ValueType != payloadType {
		return nil, fmt.Errorf("%w: event %s is not registered with payload type %s", frame.ErrContractMismatch, event, payloadType)
	}
	route, err := h.liveRouteLocked(token)
	if err != nil {
		return nil, err
	}
	delivery := &eventDelivery{}
	for _, participant := range route.participants() {
		interval, err := participant.enter(ctx)
		if err != nil {
			delivery.finish()
			return nil, err
		}
		delivery.participations = append(delivery.participations, eventParticipation{use: participant, interval: interval})
	}
	delivery.ctx, delivery.cancel = context.WithCancelCause(delivery.participations[0].interval.Context())
	for _, participation := range delivery.participations[1:] {
		interval := participation.interval
		delivery.stops = append(delivery.stops, context.AfterFunc(interval.Context(), func() {
			delivery.cancel(context.Cause(interval.Context()))
		}))
	}
	return delivery, nil
}

package browser

import (
	"context"
	"fmt"
	"slices"

	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/sdk/go"
)

// Route names the Use that carries a native event from source to receiver. Both
// must be members of that Use.
func (b *Bridge) Route(ctx context.Context, token string, scope ExitScope, source, receiver frame.ExportRef) (RouteGrant, error) {
	session, err := b.anySession(token)
	if err != nil {
		return RouteGrant{}, err
	}
	_, use, _ := b.liveScope(session, scope)
	if use == nil {
		return RouteGrant{}, fmt.Errorf("%w: a route needs a Use that runs", framehost.ErrStaleBinding)
	}
	if err := b.config.Host.ValidateUse(ctx, use.held); err != nil {
		return RouteGrant{}, err
	}
	event, members := source.Contract, use.held.Sources()
	if event.Kind != frame.EventKind || event.Mode != frame.NativeMode || receiver.Contract != event ||
		!slices.Contains(members, source) || !slices.Contains(members, receiver) {
		return RouteGrant{}, fmt.Errorf("%w: a route needs a native event, and its source and receiver must both be in the Use", frame.ErrContractMismatch)
	}
	return RouteGrant{Contract: event, Use: scope}, nil
}

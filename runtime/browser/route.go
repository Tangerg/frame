package browser

import (
	"context"
	"slices"

	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/sdk/go"
)

// Route names the Use that carries a native event between two of its members.
// It holds nothing of its own: the Use bounds every delivery.
func (b *Bridge) Route(ctx context.Context, token string, scope ExitScope, source, receiver frame.ExportRef) (RouteGrant, error) {
	session, err := b.anySession(token)
	if err != nil {
		return RouteGrant{}, err
	}
	_, use, _ := b.liveScope(session, scope)
	if use == nil {
		return RouteGrant{}, framehost.ErrStaleBinding
	}
	if err := b.config.Host.ValidateUse(ctx, use.held); err != nil {
		return RouteGrant{}, err
	}
	event, members := source.Contract, use.held.Sources()
	if event.Kind != frame.EventKind || event.Mode != frame.NativeMode || receiver.Contract != event ||
		!slices.Contains(members, source) || !slices.Contains(members, receiver) {
		return RouteGrant{}, frame.ErrContractMismatch
	}
	return RouteGrant{Contract: event, Use: use.acquired}, nil
}

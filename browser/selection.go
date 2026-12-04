package browser

import (
	"context"
	"slices"

	"github.com/Tangerg/frame/sdk/go"
	framehost "github.com/Tangerg/frame/sdk/go/host"
)

func (b *Bridge) Acquire(ctx context.Context, token string, request AcquireRequest) (grant UseGrant, returned error) {
	session, err := b.liveSession(token)
	if err != nil {
		return UseGrant{}, err
	}
	if !frame.ValidName(request.OperationID) {
		return UseGrant{}, frame.ErrInvalid
	}
	digest, err := requestDigest(request)
	if err != nil {
		return UseGrant{}, err
	}
	identity := controlRequestIdentity{Kind: acquireOperation, Realm: session.realm, Digest: digest}
	var entry *browserExecution
	var lease *snapshotLease
	operation, replay, err := b.begin(ctx, request.OperationID, identity, func(operation *controlOperation) error {
		entry, lease = b.executions.get(request.Execution.ID), b.snapshots[request.SnapshotID]
		if session.sealed {
			return errRealmSealed
		}
		if !entry.serves(session.realm, request.Execution) || !lease.capturedFor(session.realm) {
			return framehost.ErrStaleBinding
		}
		operation.execution = entry.plan.Execution.ID
		operation.parentID = request.ParentUseID
		return nil
	})
	if err != nil {
		return UseGrant{}, err
	}
	if replay {
		return operation.replayGrant(ctx)
	}
	defer func() { returned = b.finish(ctx, operation, returned) }()
	if err := b.reserveReceipt(ctx, operation); err != nil {
		return UseGrant{}, err
	}
	if err := b.takeLease(session, entry, request.SnapshotID, lease); err != nil {
		return UseGrant{}, err
	}
	plan, err := lease.bind(request.Selections)
	if err != nil {
		return UseGrant{}, err
	}
	return b.acquireUse(ctx, session, entry, plan, operation)
}

// takeLease consumes the Snapshot lease exactly once, including for an
// acquisition whose selection later fails.
func (b *Bridge) takeLease(session *realmSession, entry *browserExecution, id string, lease *snapshotLease) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if session.sealed || entry.isFenced() || b.executions.get(entry.plan.Execution.ID) != entry || b.snapshots[id] != lease {
		return framehost.ErrStaleBinding
	}
	delete(b.snapshots, id)
	return nil
}

func (b *Bridge) acquireBinding(ctx context.Context, session *realmSession, entry *browserExecution, plan framehost.BindingPlan, parentID string) (framehost.Use, error) {
	if !session.application.Valid() {
		return framehost.Use{}, framehost.ErrFenced
	}
	if parentID == "" {
		// A provider owning its own borrow would wait for itself during retirement.
		return b.config.Host.Acquire(ctx, plan, framehost.UseConfig{
			Owner: session.application, Scope: entry.setup.ScopeGrant(),
			Realm: session.realm.HostRealm(), ExecutionID: entry.plan.Execution.ID,
		})
	}
	b.mu.Lock()
	parent := b.uses[parentID]
	valid := parent != nil && parent.grant.Realm == session.realm && parent.grant.Execution == entry.plan.Execution && parent.grant.ScopeRef == entry.plan.ScopeRef && !parent.exitObserved
	b.mu.Unlock()
	if !valid {
		return framehost.Use{}, framehost.ErrStaleBinding
	}
	return b.config.Host.AcquireChild(ctx, parent.use, plan)
}

func (b *Bridge) acquireUse(ctx context.Context, session *realmSession, entry *browserExecution, plan framehost.BindingPlan, operation *controlOperation) (UseGrant, error) {
	use, err := b.acquireBinding(ctx, session, entry, plan, operation.parentID)
	if err != nil {
		return UseGrant{}, err
	}
	grant := UseGrant{OperationID: operation.id, ParentUseID: operation.parentID, ID: use.ID(), ApprovalToken: b.signer.approval(use.ID()), Authority: b.authority, Realm: session.realm, Execution: entry.plan.Execution, ScopeRef: entry.plan.ScopeRef, Objects: []ObjectRef{}}
	for _, source := range use.Sources() {
		err := framehost.BorrowExport(ctx, use, source, func(_ context.Context, object Object) error {
			grant.Objects = append(grant.Objects, object.Reference)
			return nil
		})
		if err != nil {
			use.Lifetime().BeginClose(err)
			return UseGrant{}, err
		}
	}
	if err := b.checkRequest(validateUseMethod, grant); err != nil {
		use.Lifetime().BeginClose(err)
		return UseGrant{}, err
	}
	instances := make([]string, 0, len(grant.Objects))
	for _, object := range grant.Objects {
		if !slices.Contains(instances, object.Export.InstanceID) {
			instances = append(instances, object.Export.InstanceID)
		}
	}
	if err := b.checkExitCapacity(entry.plan, UseScope, grant.ID, instances); err != nil {
		use.Lifetime().BeginClose(err)
		return UseGrant{}, err
	}
	retained := &browserUse{grant: grant, use: use}
	resource, err := use.Lifetime().Own(frame.Resource{Name: useResourcePrefix + use.ID(), Cancel: func(error) { b.fence(entry) }, Close: func(context.Context) (frame.ReleaseState, error) {
		b.mu.Lock()
		exitObserved := retained.exitObserved
		b.mu.Unlock()
		if exitObserved {
			return frame.ResourceReleased, nil
		}
		b.fence(entry)
		return frame.ResourceUnconfirmed, nil
	}})
	if err != nil {
		use.Lifetime().BeginClose(err)
		return UseGrant{}, err
	}
	retained.resource = resource
	b.mu.Lock()
	if entry.isFenced() || session.sealed {
		b.mu.Unlock()
		_ = resource.ConfirmReleased(nil)
		use.Lifetime().BeginClose(framehost.ErrFenced)
		return UseGrant{}, framehost.ErrFenced
	}
	b.uses[use.ID()] = retained
	operation.acceptGrant(grant)
	b.mu.Unlock()
	return operation.grantResult()
}

// The object list is the only mutable part of a grant. Empty lists project as [].
func (g UseGrant) detached() UseGrant {
	g.Objects = append([]ObjectRef{}, g.Objects...)
	return g
}

func (b *Bridge) originalUse(token string, grant UseGrant) (*browserUse, error) {
	session, err := b.anySession(token)
	if err != nil {
		return nil, err
	}
	b.mu.Lock()
	if session.sealed {
		b.mu.Unlock()
		return nil, errRealmSealed
	}
	retained := b.uses[grant.ID]
	current := retained != nil && !retained.exitObserved && retained.grant.Realm == session.realm
	b.mu.Unlock()
	if !current || !sameWire(retained.grant, grant) {
		return nil, framehost.ErrStaleBinding
	}
	return retained, nil
}

func (b *Bridge) ValidateUse(ctx context.Context, token string, grant UseGrant) error {
	retained, err := b.originalUse(token, grant)
	if err != nil {
		return err
	}
	return b.config.Host.ValidateUse(ctx, retained.use)
}

func (b *Bridge) Route(ctx context.Context, token string, grant UseGrant, source, receiver LocalExport) (RouteGrant, error) {
	retained, err := b.originalUse(token, grant)
	if err != nil {
		return RouteGrant{}, err
	}
	if source.Contract.Mode != framehost.NativeMode {
		return RouteGrant{}, frame.ErrContractMismatch
	}
	sourceRef, err := localSource(ctx, retained.use, source)
	if err != nil {
		return RouteGrant{}, err
	}
	receiverRef, err := localSource(ctx, retained.use, receiver)
	if err != nil {
		return RouteGrant{}, err
	}
	route := RouteGrant{ID: maximumEncodedName(), Use: retained.grant.detached()}
	if err := b.checkRequest(validateRouteMethod, route); err != nil {
		return RouteGrant{}, err
	}
	original, err := b.config.Host.NewEventRoute(ctx, retained.use, retained.use, sourceRef, receiverRef)
	if err != nil {
		return RouteGrant{}, err
	}
	b.mu.Lock()
	closed := retained.exitObserved
	b.mu.Unlock()
	if closed {
		return RouteGrant{}, frame.ErrClosed
	}
	route.ID = original.ID()
	return route, nil
}

func (b *Bridge) ValidateRoute(ctx context.Context, token string, grant RouteGrant) (framehost.ContractRef, error) {
	retained, err := b.originalUse(token, grant.Use)
	if err != nil {
		return framehost.ContractRef{}, err
	}
	route, err := b.config.Host.EventRoute(ctx, grant.ID, retained.use, retained.use)
	if err != nil {
		return framehost.ContractRef{}, err
	}
	return route.Source().Contract, nil
}

func localSource(ctx context.Context, use framehost.Use, local LocalExport) (framehost.ExportRef, error) {
	for _, source := range use.Sources() {
		var matches bool
		err := framehost.BorrowExport(ctx, use, source, func(_ context.Context, object Object) error { matches = object.Reference.Export == local; return nil })
		if err != nil {
			return framehost.ExportRef{}, err
		}
		if matches {
			return source, nil
		}
	}
	return framehost.ExportRef{}, framehost.ErrStaleBinding
}

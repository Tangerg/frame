package browser

import (
	"context"

	"github.com/Tangerg/frame"
	framehost "github.com/Tangerg/frame/host"
)

// acquirePlanRequest is the canonical identity of an AcquirePlan operation.
type acquirePlanRequest struct {
	Binding string
	Parent  string
}

// AcquirePlan admits a fresh declaration selection. Its preparation reads stay
// attached until the original Host approves the actual execution.
func (b *Bridge) AcquirePlan(ctx context.Context, token, operationID string, plan framehost.BindingPlan, parentUseID string) (grant UseGrant, returned error) {
	binding, err := plan.Snapshot()
	if err != nil {
		return UseGrant{}, err
	}
	session, err := b.liveSession(token)
	if err != nil {
		return UseGrant{}, err
	}
	if !frame.ValidName(operationID) || len(binding.Roots) != 1 || len(binding.UnitRoots) != 0 {
		return UseGrant{}, frame.ErrInvalid
	}
	canonical, err := binding.Canonical()
	if err != nil {
		return UseGrant{}, err
	}
	digest, err := requestDigest(acquirePlanRequest{Binding: canonical.String(), Parent: parentUseID})
	if err != nil {
		return UseGrant{}, err
	}
	identity := controlRequestIdentity{Kind: acquirePlanOperation, Realm: session.realm, Digest: digest}
	operation, replay, err := b.begin(ctx, operationID, identity, func(operation *controlOperation) error {
		if session.sealed {
			return errRealmSealed
		}
		operation.parentID = parentUseID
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
	// A child must enter through its parent's exact grant before any new
	// provider can execute. A root Realm bootstraps its own trusted execution.
	var executionID string
	if parentUseID == "" {
		plan, err = b.config.Host.ActivatePlan(ctx, session.realm.HostRealm(), plan)
		if err != nil {
			return UseGrant{}, err
		}
		executionID, err = plan.RootInstance()
		if err != nil {
			return UseGrant{}, err
		}
	}
	entry, err := b.planExecution(session, operation, executionID)
	if err != nil {
		return UseGrant{}, err
	}
	return b.acquireUse(ctx, session, entry, plan, operation)
}

func (b *Bridge) planExecution(session *realmSession, operation *controlOperation, executionID string) (*browserExecution, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if operation.parentID != "" {
		parent := b.uses[operation.parentID]
		if parent == nil || parent.grant.Realm != session.realm || parent.exitObserved {
			return nil, framehost.ErrStaleBinding
		}
		executionID = parent.grant.Execution.ID
	}
	entry := b.executions.get(executionID)
	if entry == nil || entry.plan.Realm != session.realm || entry.isFenced() || session.sealed {
		return nil, framehost.ErrStaleBinding
	}
	operation.execution = executionID
	return entry, nil
}

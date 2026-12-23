package browser

import (
	"context"
	"fmt"
	"slices"

	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/sdk/go"
	"github.com/samber/lo"
)

// browserUse is one Host Use that only its Runtime can end once admitted.
type browserUse struct {
	exitState
	entry    *browserExecution
	parent   *browserUse
	held     framehost.Use
	resource frame.ResourceHandle
	acquired AcquiredUse

	projectionBytes int64
}

const useResourcePrefix = "browser use "

func (e *browserExecution) useNamed(id string) *browserUse {
	use, _ := lo.Find(e.uses, func(use *browserUse) bool { return use.acquired.ID == id })
	return use
}

// lends reports whether the execution, or a Use of it, may still own a new Use.
func (e *browserExecution) lends(parent *browserUse) bool {
	return e.serves() && (parent == nil || parent.serves())
}

// through reports whether this Use is ancestor or was delegated through it.
func (u *browserUse) through(ancestor *browserUse) bool {
	for ; u != nil; u = u.parent {
		if u == ancestor {
			return true
		}
	}
	return false
}

// Acquire borrows the publications that a Runtime selected from its reads.
func (b *Bridge) Acquire(ctx context.Context, token string, request AcquireRequest) (AcquiredUse, error) {
	return b.acquire(ctx, token, request.Command, request, func(ctx context.Context, session *realmSession) (framehost.BindingPlan, ExitScope, error) {
		plan, err := b.capture(ctx, session.realm, request)
		return plan, request.Owner, err
	})
}

// acquirePlanRequest is the canonical identity of what AcquirePlan is asked for.
type acquirePlanRequest struct {
	Binding string
	Owner   ExitScope
}

// AcquirePlan borrows what the application planned for this Realm, under the
// command that the Realm's Runtime issued for it. The reads of its preparation
// stay attached until the Host approves the execution. Without an owner the Use
// belongs to the plan's single root, which is prepared first.
func (b *Bridge) AcquirePlan(ctx context.Context, token string, command CommandID, plan framehost.BindingPlan, owner ExitScope) (AcquiredUse, error) {
	binding, err := plan.Snapshot()
	if err != nil {
		return AcquiredUse{}, err
	}
	if len(binding.Roots) != 1 || len(binding.UnitRoots) != 0 {
		return AcquiredUse{}, frame.ErrInvalid
	}
	identity, err := binding.Canonical()
	if err != nil {
		return AcquiredUse{}, err
	}
	request := acquirePlanRequest{Binding: identity.String(), Owner: owner}
	return b.acquire(ctx, token, command, request, func(ctx context.Context, session *realmSession) (framehost.BindingPlan, ExitScope, error) {
		if plan.Realm() != session.realm {
			return framehost.BindingPlan{}, ExitScope{}, fmt.Errorf("%w: plan belongs to another realm", frame.ErrInvalid)
		}
		if owner != (ExitScope{}) {
			return plan, owner, nil
		}
		return b.activate(ctx, binding.Roots[0].UnitRef, plan)
	})
}

// ActivateUnit prepares a browser unit in the authenticated Realm and names the
// execution that prepared it, which can own Uses.
func (b *Bridge) ActivateUnit(ctx context.Context, token string, root frame.UnitRef) (ExitScope, error) {
	session, err := b.liveSession(token)
	if err != nil {
		return ExitScope{}, err
	}
	plan, err := b.config.Host.Plan(ctx, framehost.PlanRequest{Realm: session.realm, UnitRoots: []frame.UnitRef{root}})
	if err != nil {
		return ExitScope{}, err
	}
	_, execution, err := b.activate(ctx, root, plan)
	return execution, err
}

// activate reads the root's driver after planning. Activation rechecks the
// plan's installation generations before it can dispatch any setup.
func (b *Bridge) activate(ctx context.Context, root frame.UnitRef, plan framehost.BindingPlan) (framehost.BindingPlan, ExitScope, error) {
	driver, err := b.config.Host.UnitDriver(root)
	if err != nil {
		return framehost.BindingPlan{}, ExitScope{}, err
	}
	if driver != b {
		return framehost.BindingPlan{}, ExitScope{}, framehost.ErrUnavailable
	}
	plan, err = b.config.Host.Activate(ctx, plan)
	if err != nil {
		return framehost.BindingPlan{}, ExitScope{}, err
	}
	id, err := plan.RootInstance()
	return plan, ExitScope{ExecutionID: id}, err
}

func (b *Bridge) acquire(ctx context.Context, token string, command CommandID, request any, bind func(context.Context, *realmSession) (framehost.BindingPlan, ExitScope, error)) (AcquiredUse, error) {
	created, err := b.perform(ctx, token, command, request, func(ctx context.Context, session *realmSession) (creation, error) {
		if err := b.checkLive(session); err != nil {
			return nil, err
		}
		plan, owner, err := bind(ctx, session)
		if err != nil {
			return nil, err
		}
		acquired, err := b.acquireUse(ctx, session, plan, owner)
		if err != nil {
			return nil, err
		}
		return acquisition{bridge: b, session: session, acquired: acquired}, nil
	})
	if err != nil {
		return AcquiredUse{}, err
	}
	return created.(acquisition).acquired, nil
}

type acquisition struct {
	bridge   *Bridge
	session  *realmSession
	acquired AcquiredUse
}

// withdraw settles the Use on the word of the Runtime that gives it up, just as
// the proof of its exit would.
func (a acquisition) withdraw(ctx context.Context) error {
	entry, use, live := a.bridge.liveScope(a.session, a.acquired.Scope())
	if !live {
		return nil
	}
	return a.bridge.settleUses(ctx, a.bridge.exitUses(entry, use))
}

func (b *Bridge) acquireUse(ctx context.Context, session *realmSession, plan framehost.BindingPlan, owner ExitScope) (AcquiredUse, error) {
	b.mu.Lock()
	entry, parent, live := session.liveScopeLocked(owner)
	serving := live && entry.lends(parent)
	b.mu.Unlock()
	if !serving {
		return AcquiredUse{}, framehost.ErrStaleBinding
	}
	var held framehost.Use
	var err error
	if parent == nil {
		held, err = b.config.Host.Acquire(ctx, plan, framehost.UseConfig{
			Owner: entry.owner, Scope: entry.setup.ScopeGrant(), ExecutionID: owner.ExecutionID,
		})
	} else {
		held, err = b.config.Host.AcquireChild(ctx, parent.held, plan)
	}
	if err != nil {
		return AcquiredUse{}, err
	}
	use := &browserUse{
		entry: entry, parent: parent, held: held,
		acquired: AcquiredUse{ID: held.ID(), Owner: owner, Objects: []string{}},
	}
	if err := b.registerUse(ctx, use); err != nil {
		held.Lifetime().BeginClose(err)
		return AcquiredUse{}, err
	}
	return use.acquired, nil
}

// registerUse checks the owner again in the step that makes the Use known, so an
// exit that covers the owner always finds it.
func (b *Bridge) registerUse(ctx context.Context, use *browserUse) error {
	for _, source := range use.held.Sources() {
		if err := framehost.BorrowExport(ctx, use.held, source, func(_ context.Context, object Object) error {
			use.acquired.Objects = append(use.acquired.Objects, object.ID)
			return nil
		}); err != nil {
			return err
		}
	}
	if err := b.checkResponse(use.acquired); err != nil {
		return err
	}
	entry := use.entry
	resource, err := use.held.Lifetime().Own(frame.Resource{
		Name:   useResourcePrefix + use.acquired.ID,
		Cancel: func(error) { b.fence(entry.session, &use.exitState) },
		Close:  func(context.Context) (frame.ReleaseState, error) { return b.closeUse(use), nil },
	})
	if err != nil {
		return err
	}
	use.resource = resource
	b.mu.Lock()
	defer b.mu.Unlock()
	if use.fenced || !entry.lends(use.parent) {
		return framehost.ErrStaleBinding
	}
	if use.projectionBytes, err = b.reserveProjectionLocked(entry.session, use.acquired.Scope()); err != nil {
		return err
	}
	entry.uses = append(entry.uses, use)
	return nil
}

// closeUse runs once the Use is fenced, so its admission is final. One that its
// Runtime never touched ends here; any other waits for the exit it is owed.
func (b *Bridge) closeUse(use *browserUse) frame.ReleaseState {
	b.mu.Lock()
	defer b.mu.Unlock()
	if use.admitted {
		return frame.ResourceUnconfirmed
	}
	b.forgetUseLocked(use)
	return frame.ResourceReleased
}

func (b *Bridge) forgetUseLocked(use *browserUse) {
	entry := use.entry
	index := slices.Index(entry.uses, use)
	if index < 0 {
		return
	}
	entry.uses = slices.Delete(entry.uses, index, index+1)
	entry.session.projectionBytes -= use.projectionBytes
}

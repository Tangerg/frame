package host

import (
	"context"

	"github.com/Tangerg/frame/internal/operation"
	"github.com/Tangerg/frame/sdk/go"
)

type UseObservation struct {
	Close           *frame.CloseOutcome
	SettlementError error
}

// ObserveUse keeps the original Lifetime's close separate from the outcome of
// settling its durable approval. Observation cannot retry or release either.
func (h *hostState) ObserveUse(id string) (UseObservation, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	use := h.uses.byID[id]
	if use == nil {
		return UseObservation{}, false
	}
	observed := UseObservation{SettlementError: use.retirement.Failure()}
	if outcome, closing := use.lifetime.CloseOutcome(); closing {
		observed.Close = &outcome
	}
	return observed, true
}

// retire ends the Use: its Lifetime closes, its approval settles and the Host
// drops its references. Only an explicit Use or Host close may repeat a failed
// settlement, which keeps the original approval and proof.
func (u *useBorrow) retire() (struct{}, error) {
	<-u.initialized
	exit := u.lifetime.BeginClose(frame.ErrClosed)
	// This join cannot be cancelled; cleanup diagnostics cannot invalidate its proof.
	outcome, _ := exit.WaitReleased(context.Background())
	proof, _ := exit.ReleaseProof()
	if err := u.settle(proof); err != nil {
		return struct{}{}, err
	}
	u.release(u.causes.Load().Join(outcome.Err()))
	return struct{}{}, nil
}

func (u *useBorrow) settle(proof frame.ReleaseProof) error {
	if u.approval == nil {
		return nil
	}
	err := frame.ErrCallbackExited
	defer func() {
		if err != nil {
			u.host.admission.RequireRecovery(err)
		}
	}()
	err = frame.InvokeCallback("use settlement", func() error {
		return u.host.durable.SettleUse(context.Background(), u.approval.clone(), proof)
	})
	if err != nil {
		return err
	}
	u.approval = nil
	return nil
}

// Release the original holds and their index entries together before
// notifying the parent lifetimes that this Use has retired.
func (u *useBorrow) release(diagnostic error) {
	for _, stop := range u.stops {
		stop()
	}
	h := u.host
	h.mu.Lock()
	for _, hold := range u.instanceHolds {
		hold.work.Finish()
	}
	ownerResource, hostResource := u.ownerResource, u.hostResource
	h.uses.remove(u)
	u.members = nil
	u.index = memberIndex{}
	u.instanceHolds = nil
	u.reach = nil
	u.stops = nil
	u.hostResource = frame.ResourceHandle{}
	u.ownerResource = frame.ResourceHandle{}
	u.owner = frame.Lifetime{}
	u.scope = ScopeGrant{}
	u.host = nil
	h.mu.Unlock()
	u.causes.Store(new(frame.CloseCauses))
	if ownerResource.Valid() {
		_ = ownerResource.ConfirmReleased(diagnostic)
	}
	if hostResource.Valid() {
		_ = hostResource.ConfirmReleased(diagnostic)
	}
}

func (u Use) Close(ctx context.Context) (frame.CloseOutcome, error) {
	if u.borrow == nil {
		return frame.CloseOutcome{}, frame.ErrInvalid
	}
	causes := u.borrow.causes.Load()
	return u.borrow.join(ctx, u.borrow.retirement.Attempt(), causes)
}

// join reports the close of the Use's Lifetime and then how this attempt ended.
func (u *useBorrow) join(ctx context.Context, attempt *operation.Completion[struct{}], causes *frame.CloseCauses) (frame.CloseOutcome, error) {
	outcome, err := u.lifetime.BeginClose(frame.ErrClosed).Wait(ctx)
	if !outcome.Released {
		return outcome, causes.Join(err)
	}
	if _, settleErr := attempt.Wait(ctx); settleErr != nil {
		outcome.Released = false
		outcome.Pending = append(outcome.Pending, useRetirementPrefix+u.id)
		return outcome, causes.Join(outcome.Err(), settleErr)
	}
	return outcome, causes.Join(err)
}

// WaitRetired joins the original exit, including stable execution-protection
// settlement and removal of Host references. It never starts a second cleanup.
func (u Use) WaitRetired(ctx context.Context) (frame.CloseOutcome, error) {
	if u.borrow == nil {
		return frame.CloseOutcome{}, frame.ErrInvalid
	}
	if _, err := operation.Await(ctx, u.borrow.retirement.Settled()); err != nil {
		return frame.CloseOutcome{}, err
	}
	outcome, _ := u.borrow.lifetime.CloseOutcome()
	return outcome, outcome.Err()
}

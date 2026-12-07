package host

import (
	"context"
	"sync"

	"github.com/Tangerg/frame/sdk/go"
)

type retirementState uint8

const (
	retirementPending retirementState = iota
	retirementFailed
	retirementRetrying
	retirementComplete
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
	var observed UseObservation
	if failure := use.retirement.observeFailure(); failure != nil {
		observed.SettlementError = failure.cause
	}
	if outcome, closing := use.lifetime.CloseOutcome(); closing {
		observed.Close = &outcome
	}
	return observed, true
}

// Retry authority belongs to this failed attempt, not to its notification.
type releaseFailure struct {
	cause error
	retry chan struct{}
}

// Retirement retains original causes until both physical exit and settlement
// complete. Lifetime alone may already have discarded its weak observation.
type useRetirement struct {
	mu      sync.Mutex
	state   retirementState
	failure *releaseFailure
	changed chan struct{}
	causes  *frame.CloseCauses
	done    chan struct{}
}

func newUseRetirement(lifetime frame.Lifetime) *useRetirement {
	return &useRetirement{changed: make(chan struct{}), done: make(chan struct{}), causes: lifetime.ObserveCloseCauses()}
}

func (r *useRetirement) observeCauses() *frame.CloseCauses {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.causes
}

func (r *useRetirement) observeFailure() *releaseFailure {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.failure
}

func (r *useRetirement) fail(err error) <-chan struct{} {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err == nil || r.state != retirementPending && r.state != retirementRetrying {
		panic("host: invalid release settlement failure")
	}
	r.failure = &releaseFailure{cause: err, retry: make(chan struct{})}
	r.state = retirementFailed
	close(r.changed)
	r.changed = make(chan struct{})
	return r.failure.retry
}

func (r *useRetirement) complete() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.state != retirementPending && r.state != retirementRetrying {
		panic("host: invalid use retirement completion")
	}
	r.state = retirementComplete
	r.failure = nil
	r.causes = nil
	close(r.done)
	close(r.changed)
}

func (r *useRetirement) requestRetry() (*releaseFailure, *frame.CloseCauses) {
	r.mu.Lock()
	defer r.mu.Unlock()
	// A fast retry can complete and detach the causes before its caller waits.
	failure, causes := r.failure, r.causes
	if r.state == retirementFailed {
		r.state = retirementRetrying
		close(failure.retry)
	}
	return failure, causes
}

func (r *useRetirement) await(ctx context.Context, observed *releaseFailure) error {
	var canceled error
	r.mu.Lock()
	for {
		switch r.state {
		case retirementComplete:
			r.mu.Unlock()
			return nil
		case retirementFailed, retirementRetrying:
			if r.state == retirementFailed || r.failure != observed {
				err := r.failure.cause
				r.mu.Unlock()
				return err
			}
		}
		if canceled != nil {
			r.mu.Unlock()
			return canceled
		}
		changed := r.changed
		r.mu.Unlock()
		select {
		case <-changed:
		case <-ctx.Done():
			canceled = frame.ContextError(ctx)
		}
		r.mu.Lock()
	}
}

func (u *useBorrow) retireAfterClose() {
	<-u.initialized
	causes := u.retirement.observeCauses()
	operation := u.lifetime.BeginClose(frame.ErrClosed)
	// This join cannot be cancelled; cleanup diagnostics cannot invalidate its proof.
	outcome, _ := operation.WaitReleased(context.Background())
	proof, _ := operation.ReleaseProof()
	u.retireWithProof(proof, causes.Join(outcome.Err()))
}

// A settlement that fails or exits keeps the original approval and proof.
// Only an explicit Use or Host close can authorize the next attempt.
func (u *useBorrow) retireWithProof(proof frame.ReleaseProof, diagnostic error) {
	if approval := u.approval; approval != nil {
		h := u.host
		err := frame.ErrCallbackExited
		defer func() {
			if err == nil {
				return
			}
			h.admission.RequireRecovery(err)
			retry := u.retirement.fail(err)
			go func() {
				<-retry
				u.retireWithProof(proof, diagnostic)
			}()
		}()
		err = frame.InvokeCallback("use settlement", func() error {
			return h.durable.SettleUse(context.Background(), approval.clone(), proof)
		})
		if err != nil {
			return
		}
		u.approval = nil
	}
	u.retire(diagnostic)
	u.retirement.complete()
}

// Actual hold release and removal from Host commit together. Diagnostic
// forwarding can reenter admission and must observe the released edges.
func (u *useBorrow) retire(diagnostic error) {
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
	u.selections = nil
	u.instanceHolds = nil
	u.reachable = nil
	u.stops = nil
	u.hostResource = frame.ResourceHandle{}
	u.ownerResource = frame.ResourceHandle{}
	u.owner = frame.Lifetime{}
	u.scope = ScopeGrant{}
	u.host = nil
	h.mu.Unlock()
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
	borrow := u.borrow
	observed, causes := borrow.retirement.requestRetry()
	return borrow.close(ctx, observed, causes)
}

func (u *useBorrow) close(ctx context.Context, observed *releaseFailure, causes *frame.CloseCauses) (frame.CloseOutcome, error) {
	if causes == nil {
		causes = new(frame.CloseCauses)
	}
	outcome, err := u.lifetime.BeginClose(frame.ErrClosed).Wait(ctx)
	if !outcome.Released {
		return outcome, causes.Join(err)
	}
	if settleErr := u.retirement.await(ctx, observed); settleErr != nil {
		outcome.Released = false
		outcome.Pending = append(outcome.Pending, useRetirementPrefix+u.id)
		return outcome, causes.Join(err, settleErr)
	}
	return outcome, causes.Join(err)
}

// WaitRetired joins the original exit, including stable execution-protection
// settlement and removal of Host references. It never starts a second cleanup.
func (u Use) WaitRetired(ctx context.Context) (frame.CloseOutcome, error) {
	if u.borrow == nil {
		return frame.CloseOutcome{}, frame.ErrInvalid
	}
	borrow := u.borrow
	if _, err := frame.AwaitCompletion(ctx, borrow.retirement.done); err != nil {
		return frame.CloseOutcome{}, err
	}
	outcome, _ := borrow.lifetime.CloseOutcome()
	return outcome, outcome.Err()
}

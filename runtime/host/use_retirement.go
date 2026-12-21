package host

import (
	"context"
	"sync"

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
	observed := UseObservation{SettlementError: use.retirement.settlementError()}
	if outcome, closing := use.lifetime.CloseOutcome(); closing {
		observed.Close = &outcome
	}
	return observed, true
}

// An attempt publishes one result. Waiters keep that result even if another
// caller retries and settles the approval before they resume.
type releaseAttempt struct {
	done    chan struct{}
	causes  *frame.CloseCauses
	retryOf error
	err     error
}

func (a *releaseAttempt) await(ctx context.Context) error {
	if _, err := frame.AwaitCompletion(ctx, a.done); err != nil {
		return err
	}
	return a.err
}

// Only an explicit close can consume the failed attempt's continuation.
// Full retirement spans all attempts and releases the local cause observation.
type useRetirement struct {
	mu      sync.Mutex
	attempt *releaseAttempt
	retry   func()
	retired chan struct{}
}

func newUseRetirement(lifetime frame.Lifetime) useRetirement {
	return useRetirement{attempt: &releaseAttempt{done: make(chan struct{}), causes: lifetime.ObserveCloseCauses()}}
}

func (r *useRetirement) current() *releaseAttempt {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.attempt
}

func (r *useRetirement) settlementError() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.attempt == nil {
		return nil
	}
	if r.attempt.err != nil {
		return r.attempt.err
	}
	return r.attempt.retryOf
}

func (r *useRetirement) fail(err error, retry func()) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.attempt.err = err
	r.retry = retry
	close(r.attempt.done)
}

func (r *useRetirement) complete() {
	r.mu.Lock()
	defer r.mu.Unlock()
	close(r.attempt.done)
	r.attempt = nil
	if r.retired != nil {
		close(r.retired)
		r.retired = nil
	}
}

func (r *useRetirement) waitRetired(ctx context.Context) error {
	r.mu.Lock()
	if r.attempt == nil {
		r.mu.Unlock()
		return nil
	}
	if r.retired == nil {
		r.retired = make(chan struct{})
	}
	retired := r.retired
	r.mu.Unlock()
	_, err := frame.AwaitCompletion(ctx, retired)
	return err
}

func (r *useRetirement) requestRetry() *releaseAttempt {
	r.mu.Lock()
	defer r.mu.Unlock()
	if retry := r.retry; retry != nil {
		r.attempt = &releaseAttempt{done: make(chan struct{}), causes: r.attempt.causes, retryOf: r.attempt.err}
		r.retry = nil
		go retry()
	}
	return r.attempt
}

func (u *useBorrow) retireAfterClose() {
	<-u.initialized
	causes := u.retirement.current().causes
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
			u.retirement.fail(err, func() { u.retireWithProof(proof, diagnostic) })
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

// Release the original holds and their index entries together before
// notifying the parent lifetimes that this Use has retired.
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
	u.index = memberIndex{}
	u.instanceHolds = nil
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
	return borrow.close(ctx, borrow.retirement.requestRetry())
}

func (u *useBorrow) close(ctx context.Context, attempt *releaseAttempt) (frame.CloseOutcome, error) {
	outcome, err := u.lifetime.BeginClose(frame.ErrClosed).Wait(ctx)
	if attempt == nil {
		return outcome, err
	}
	if !outcome.Released {
		return outcome, attempt.causes.Join(err)
	}
	if settleErr := attempt.await(ctx); settleErr != nil {
		outcome.Released = false
		outcome.Pending = append(outcome.Pending, useRetirementPrefix+u.id)
		return outcome, attempt.causes.Join(outcome.Err(), settleErr)
	}
	return outcome, attempt.causes.Join(err)
}

// WaitRetired joins the original exit, including stable execution-protection
// settlement and removal of Host references. It never starts a second cleanup.
func (u Use) WaitRetired(ctx context.Context) (frame.CloseOutcome, error) {
	if u.borrow == nil {
		return frame.CloseOutcome{}, frame.ErrInvalid
	}
	borrow := u.borrow
	if err := borrow.retirement.waitRetired(ctx); err != nil {
		return frame.CloseOutcome{}, err
	}
	outcome, _ := borrow.lifetime.CloseOutcome()
	return outcome, outcome.Err()
}

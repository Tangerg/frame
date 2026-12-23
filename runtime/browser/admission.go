package browser

import (
	"context"
	"database/sql"
	"errors"
	"strconv"

	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/sdk/go"
)

// An unadmitted execution exits without having run, so its proof is a fixed
// document the Host can produce alone.
const (
	unadmittedExitKind     = "not-admitted"
	unadmittedExitEvidence = `{"admitted":false}`
)

func unadmittedExitProof(attempt framehost.Attempt) framehost.ExitProof {
	return attempt.LocalExit(unadmittedExitKind, unadmittedExitEvidence)
}

func isUnadmittedRecord(record framehost.AttemptRecord) bool {
	return record.ExitProven() && record.Proof.Kind == unadmittedExitKind
}

// Poll does not transfer an exit obligation. The Runtime reserves its original
// pending owner before this call, so a lost reply cannot orphan admitted work.
func (b *Bridge) AdmitPlan(ctx context.Context, token string, plan LocalPlan) (PlanAdmissionDecision, error) {
	session, err := b.anySession(token)
	if err != nil {
		return "", err
	}
	if plan.Protocol != Protocol || plan.Authority.ID != b.authority.ID || plan.Realm != session.realm {
		return "", framehost.ErrStaleBinding
	}
	if err := frame.ContextError(ctx); err != nil {
		return "", err
	}
	b.mu.Lock()
	entry := session.executions[plan.Execution.ID]
	if entry == nil {
		b.mu.Unlock()
		return b.recordedAdmission(ctx, plan)
	}
	if !sameWire(entry.plan, plan) {
		b.mu.Unlock()
		return "", framehost.ErrStaleBinding
	}
	runtimeOwnsExit := entry.runtimeOwnsExit()
	// The pending Runtime owner already exists. A failed currentness check
	// must retain that owner instead of racing a Host non-admission proof.
	cleanup := session.sealed || !entry.admitRuntime()
	b.mu.Unlock()
	switch {
	case !cleanup:
		return b.admitCurrent(ctx, session, entry, plan)
	case runtimeOwnsExit:
		return b.recordedAdmission(ctx, plan)
	default:
		return b.refuseUnadmitted(ctx, entry, plan)
	}
}

// refuseUnadmitted settles a plan that may no longer start and never reached
// its Runtime. An unconfirmed close leaves the recorded attempt to answer.
func (b *Bridge) refuseUnadmitted(ctx context.Context, entry *browserExecution, plan LocalPlan) (PlanAdmissionDecision, error) {
	state, err := b.closeExecution(ctx, entry)
	if err != nil {
		return "", err
	}
	if state == frame.ResourceReleased {
		return PlanNotAdmitted, nil
	}
	return b.recordedAdmission(ctx, plan)
}

func (b *Bridge) admitCurrent(ctx context.Context, session *realmSession, entry *browserExecution, plan LocalPlan) (PlanAdmissionDecision, error) {
	if err := entry.setup.ValidateCurrent(ctx); err != nil {
		b.fence(entry)
		if !errors.Is(err, framehost.ErrStaleBinding) && !errors.Is(err, framehost.ErrFenced) && !errors.Is(err, frame.ErrClosed) {
			return "", err
		}
		return b.recordedAdmission(ctx, plan)
	}
	b.mu.Lock()
	live := session.executions[plan.Execution.ID] == entry && !entry.isFenced() && !session.sealed
	b.mu.Unlock()
	if !live {
		return b.recordedAdmission(ctx, plan)
	}
	return PlanAdmitted, nil
}

// recordedAdmission answers for a plan that no longer starts from the durable
// attempt, which alone knows whether the Runtime still owes a proof.
func (b *Bridge) recordedAdmission(ctx context.Context, plan LocalPlan) (PlanAdmissionDecision, error) {
	record, err := b.store.Attempt(ctx, plan.Execution.ID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", framehost.ErrUnavailable
	}
	if err != nil {
		return "", err
	}
	attempt := record.Attempt
	if !matchesAttempt(attempt, plan.Authority, plan.Realm, plan.Execution) || plan.ScopeRef != scopeRef(attempt.Scope, attempt.ScopeGeneration) {
		return "", framehost.ErrStaleBinding
	}
	switch {
	case isUnadmittedRecord(record):
		return PlanNotAdmitted, nil
	case record.ExitProven():
		return PlanSettled, nil
	default:
		return PlanCleanupRequired, nil
	}
}

func matchesAttempt(attempt framehost.Attempt, authority Authority, realm framehost.RealmID, execution Execution) bool {
	return attempt.Profile == frame.BrowserJS && attempt.ID == execution.ID &&
		attempt.Realm == string(realm) && authority.Epoch == strconv.FormatUint(attempt.Epoch, 10) &&
		execution.Generation == strconv.FormatUint(attempt.Generation, 10)
}

func scopeRef(id framehost.ScopeID, generation uint64) ScopeRef {
	return ScopeRef{ScopeID: string(id), ScopeGeneration: strconv.FormatUint(generation, 10)}
}

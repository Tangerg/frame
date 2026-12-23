package browser

import (
	"context"
	"strconv"

	framehost "github.com/Tangerg/frame/runtime/host"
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

// AdmitPlan makes a Runtime the owner of an execution's exit, before that
// Runtime may run anything. Repeating it asks again whether the plan is still
// current; a Runtime that is refused states the exit of what it prepared.
func (b *Bridge) AdmitPlan(ctx context.Context, token, executionID string) error {
	session, err := b.anySession(token)
	if err != nil {
		return err
	}
	b.mu.Lock()
	entry := session.executions[executionID]
	admitted := entry.admitRuntime()
	b.mu.Unlock()
	if !admitted {
		return framehost.ErrStaleBinding
	}
	return entry.setup.ValidateCurrent(ctx)
}

func scopeRef(id framehost.ScopeID, generation uint64) ScopeRef {
	return ScopeRef{ScopeID: string(id), ScopeGeneration: strconv.FormatUint(generation, 10)}
}

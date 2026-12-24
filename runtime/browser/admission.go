package browser

import (
	"context"

	framehost "github.com/Tangerg/frame/runtime/host"
)

var errNotRunning = tell(framehost.ErrStaleBinding, "the execution or the Use does not run")

type exitState struct{ admitted, fenced bool }

func (s *exitState) serves() bool { return s.admitted && !s.fenced }

func (s *exitState) draining() bool { return s.admitted && s.fenced }

// Admit hands a scope to its Runtime. Before the reply the Runtime may touch
// nothing in the scope, and afterwards it owes the scope's exit. The request
// can be repeated.
func (b *Bridge) Admit(ctx context.Context, token string, scope ExitScope) error {
	session, err := b.anySession(token)
	if err != nil {
		return err
	}
	entry, use, live := b.liveScope(session, scope)
	if !live {
		return errNotRunning
	}
	state := &entry.exitState
	if use == nil {
		err = entry.setup.ValidateCurrent(ctx)
	} else {
		state = &use.exitState
		err = b.config.Host.ValidateUse(ctx, use.held)
	}
	if err != nil {
		return err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if state.fenced {
		return errNotRunning
	}
	state.admitted = true
	return nil
}

func (b *Bridge) liveScope(session *realmSession, scope ExitScope) (entry *browserExecution, use *browserUse, live bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return session.liveScopeLocked(scope)
}

func (s *realmSession) liveScopeLocked(scope ExitScope) (entry *browserExecution, use *browserUse, live bool) {
	entry = s.executions[scope.ExecutionID]
	if entry == nil || scope.UseID == "" {
		return entry, nil, entry != nil
	}
	use = entry.useNamed(scope.UseID)
	return entry, use, use != nil
}

func (b *Bridge) fence(session *realmSession, state *exitState) {
	b.mu.Lock()
	defer b.mu.Unlock()
	session.fenceLocked(state)
}

func (s *realmSession) fenceLocked(state *exitState) {
	if !state.fenced {
		state.fenced = true
		s.advanceProjection()
	}
}

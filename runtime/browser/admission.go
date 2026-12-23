package browser

import (
	"context"

	framehost "github.com/Tangerg/frame/runtime/host"
)

// exitState is what the Host knows about one exit scope. Before its Runtime is
// admitted the Host alone settles the scope; afterwards that Runtime owes the
// exit. A fence is final, whether the Host withdrew the scope or its Runtime
// stated the exit, so no scope is admitted once it may be settled.
type exitState struct{ admitted, fenced bool }

// serves reports whether the scope may still take on work.
func (s *exitState) serves() bool { return s.admitted && !s.fenced }

// draining reports whether only the settlement of its Runtime's exit is left.
func (s *exitState) draining() bool { return s.admitted && s.fenced }

// Admit hands a scope to its Runtime, which may touch nothing there before this
// acknowledgement and owes the scope's exit after it. Repeating it asks again.
func (b *Bridge) Admit(ctx context.Context, token string, scope ExitScope) error {
	session, err := b.anySession(token)
	if err != nil {
		return err
	}
	entry, use, live := b.liveScope(session, scope)
	if !live {
		return framehost.ErrStaleBinding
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
		return framehost.ErrStaleBinding
	}
	state.admitted = true
	return nil
}

// liveScope finds what a Runtime named. The Use is nil for a whole execution.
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

// Only a serving scope has a Runtime to ask for its exit.
func (s *realmSession) fenceLocked(state *exitState) {
	serving := state.serves()
	state.fenced = true
	if serving {
		s.advanceProjection()
	}
}

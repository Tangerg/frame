package host

import (
	"context"
	"fmt"

	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
)

type scopeNamespace uint8

const (
	applicationNamespace scopeNamespace = iota
	installationNamespace
)

func (n scopeNamespace) wirePrefix() string {
	if n == installationNamespace {
		return "installation/"
	}
	return "application/"
}

type scopeKey struct {
	namespace scopeNamespace
	id        ScopeID
}

func applicationScope(id ScopeID) scopeKey { return scopeKey{namespace: applicationNamespace, id: id} }

func installationScope(id frame.InstallationID) scopeKey {
	return scopeKey{namespace: installationNamespace, id: ScopeID(id)}
}

type scopeState struct{ generation *scopeGeneration }

type scopeGeneration struct {
	owner   *admissionState
	key     scopeKey
	number  uint64
	context context.Context
	cancel  context.CancelFunc
}

func (g *scopeGeneration) open() bool { return g.context.Err() == nil }

func (a *admissionState) captureScope(key scopeKey) *scopeState {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.scopes[key]
}

type ScopeObservation struct {
	ID         ScopeID
	Generation uint64
	Fenced     bool
}

// ScopeGrant permits work in one generation of a scope. Fencing ends every copy
// of it.
type ScopeGrant struct{ *scopeGeneration }

func (g ScopeGrant) ID() ScopeID {
	if !g.Valid() {
		return ""
	}
	return g.key.id
}

func (g ScopeGrant) Generation() uint64 {
	if !g.Valid() {
		return 0
	}
	return g.number
}

func (g ScopeGrant) Valid() bool { return g.scopeGeneration != nil }

func (g ScopeGrant) fenced() bool { return g.Valid() && !g.open() }

// WireID names the scope to another realm. It differs between an application
// scope and an installation with the same name.
func (g ScopeGrant) WireID() ScopeID {
	if !g.Valid() {
		return ""
	}
	return ScopeID(g.key.namespace.wirePrefix() + framevalue.Hash([]byte(g.key.id)).String())
}

func (a *admissionState) OpenScope(ctx context.Context, id ScopeID) (ScopeGrant, error) {
	if err := id.Validate(); err != nil {
		return ScopeGrant{}, err
	}
	var grant ScopeGrant
	err := a.Admit(ctx, func(context.Context) error {
		var err error
		grant, err = a.openScope(applicationScope(id))
		return err
	})
	return grant, err
}

func (a *admissionState) checkScopeCapacity(keys ...scopeKey) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	missing := make(map[scopeKey]bool, len(keys))
	for _, key := range keys {
		if _, exists := a.scopes[key]; !exists {
			missing[key] = true
		}
	}
	if len(a.scopes)+len(missing) > a.limits.MaxScopes {
		return fmt.Errorf("%w: MaxScopes is %d", frame.ErrCapacity, a.limits.MaxScopes)
	}
	return nil
}

func (a *admissionState) openScope(key scopeKey) (ScopeGrant, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	state, exists := a.scopes[key]
	if !exists && len(a.scopes) >= a.limits.MaxScopes {
		return ScopeGrant{}, fmt.Errorf("%w: MaxScopes is %d", frame.ErrCapacity, a.limits.MaxScopes)
	}
	if !exists || !state.generation.open() {
		state = a.nextGenerationLocked(key, state)
	}
	return ScopeGrant{scopeGeneration: state.generation}, nil
}

func (a *admissionState) restoreScope(key scopeKey, admitted *scopeState) (ScopeGrant, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	state, exists := a.scopes[key]
	if !exists || admitted != nil && state == admitted {
		if !exists && len(a.scopes) >= a.limits.MaxScopes {
			return ScopeGrant{}, fmt.Errorf("%w: MaxScopes is %d", frame.ErrCapacity, a.limits.MaxScopes)
		}
		state = a.nextGenerationLocked(key, state)
	}
	return ScopeGrant{scopeGeneration: state.generation}, nil
}

func (a *admissionState) nextGenerationLocked(key scopeKey, previous *scopeState) *scopeState {
	var number uint64
	if previous != nil {
		previous.generation.cancel()
		number = previous.generation.number
	}
	ctx, cancel := context.WithCancel(context.Background())
	next := &scopeState{generation: &scopeGeneration{owner: a, key: key, number: number + 1, context: ctx, cancel: cancel}}
	a.scopes[key] = next
	return next
}

// FenceScope ends every grant of the scope at once. It does not wait for the
// work that runs under them.
func (a *admissionState) FenceScope(id ScopeID) { a.fenceScope(applicationScope(id)) }

func (a *admissionState) fenceScope(key scopeKey) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if state, exists := a.scopes[key]; exists {
		state.generation.cancel()
		a.scopes[key] = &scopeState{generation: state.generation}
	}
}

// Scope also works while recovery is required.
func (a *admissionState) Scope(id ScopeID) (ScopeObservation, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	state, exists := a.scopes[applicationScope(id)]
	if !exists {
		return ScopeObservation{}, false
	}
	return ScopeObservation{ID: id, Generation: state.generation.number, Fenced: !state.generation.open()}, true
}

func (a *admissionState) ValidateScope(grant ScopeGrant) error {
	switch {
	case !grant.Valid():
		return fmt.Errorf("%w: the ScopeGrant is empty", ErrFenced)
	case grant.owner != a:
		return fmt.Errorf("%w: the ScopeGrant for %s belongs to another Admission", ErrFenced, grant.ID())
	case !grant.open():
		return fmt.Errorf("%w: %s", ErrFenced, grant.ID())
	}
	return nil
}

package browser

import (
	"context"
	"slices"

	framehost "github.com/Tangerg/frame/runtime/host"
)

// Prove settles the exit that a Runtime states for a scope. The request can be
// repeated. The scope may also belong to an earlier Host.
func (b *Bridge) Prove(ctx context.Context, token string, exited ExitScope) error {
	session, err := b.anySession(token)
	if err != nil {
		return err
	}
	proof := exited.proof(session.realm)
	entry, use, live := b.liveScope(session, exited)
	switch {
	case !live:
		return b.store.SettleRealmExit(ctx, exited.UseID, proof)
	case use != nil:
		return b.settleUses(ctx, b.exitUses(entry, use))
	default:
		return b.exitExecution(ctx, entry, proof)
	}
}

const (
	executionExitKind = "browser-execution"
	useExitKind       = "browser-use"
)

func (s ExitScope) proof(realm framehost.RealmID) framehost.ExitProof {
	kind := executionExitKind
	if s.UseID != "" {
		kind = useExitKind
	}
	return framehost.ExitProof{AttemptID: s.ExecutionID, Realm: string(realm), Kind: kind, Evidence: wireBytes(s)}
}

func (b *Bridge) exitExecution(ctx context.Context, entry *browserExecution, proof framehost.ExitProof) error {
	b.mu.Lock()
	entry.fenced = true
	admitted := entry.admitted
	b.mu.Unlock()
	if !admitted {
		return b.retireExecution(ctx, entry)
	}
	if err := b.withdrawExecution(ctx, entry); err != nil {
		return err
	}
	if err := b.settleUses(ctx, b.exitUses(entry, nil)); err != nil {
		return err
	}
	if outcome, err := entry.owner.Close(ctx); !outcome.Released {
		return err
	}
	if err := entry.protection.Settle(ctx, proof); err != nil {
		return err
	}
	if err := entry.resource.ConfirmReleased(nil); err != nil {
		return err
	}
	b.removeExecution(entry)
	return nil
}

func (b *Bridge) exitUses(entry *browserExecution, root *browserUse) []*browserUse {
	b.mu.Lock()
	defer b.mu.Unlock()
	var covered []*browserUse
	for _, use := range slices.Backward(entry.uses) {
		if root == nil || use.through(root) {
			use.fenced = true
			covered = append(covered, use)
		}
	}
	return covered
}

func (b *Bridge) settleUses(ctx context.Context, covered []*browserUse) error {
	for _, use := range covered {
		if err := use.resource.ConfirmReleased(nil); err != nil {
			return err
		}
		if outcome, err := use.held.Close(ctx); !outcome.Released {
			return err
		}
		b.mu.Lock()
		b.forgetUseLocked(use)
		b.mu.Unlock()
	}
	return nil
}

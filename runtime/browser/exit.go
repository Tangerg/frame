package browser

import (
	"context"
	"slices"

	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/sdk/go"
)

// Prove settles an exit that a Runtime states. The scope alone identifies the
// exit, so a repeat only finishes what an interrupted call left open. A scope
// this Host does not run has either settled already or belongs to an earlier
// Host, whose durable record is all that is left of it.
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
	proof := framehost.ExitProof{AttemptID: s.ExecutionID, Realm: string(realm), ExitID: s.ExecutionID, Kind: executionExitKind, Evidence: wireBytes(s)}
	if s.UseID != "" {
		proof.ExitID, proof.Kind = s.UseID, useExitKind
	}
	return proof
}

// exitExecution settles an execution from the proof of its exit, along with
// every Use it owns and every publication it made. An execution that no Runtime
// was admitted to ran nothing, so the Host's own proof settles that one.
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
	covered := b.exitUses(entry, nil)
	// Closing the owner also ends acquisitions that have yet to register a Use.
	closing := entry.owner.BeginClose(frame.ErrClosed)
	if err := b.settleUses(ctx, covered); err != nil {
		return err
	}
	if outcome, err := closing.Wait(ctx); !outcome.Released {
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

// exitUses fences the Uses that one exit covers and lists each before the Use it
// was delegated through. A nil root covers the whole execution.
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

// settleUses waits for the durable settlement of each Use. Only an explicit
// close retries one that failed before, which its parent would wait for.
func (b *Bridge) settleUses(ctx context.Context, covered []*browserUse) error {
	for _, use := range covered {
		if err := use.resource.ConfirmReleased(nil); err != nil {
			return err
		}
		// Released cleanup diagnostics are retained by the original Close. They
		// do not turn confirmed release back into uncertainty.
		if outcome, err := use.held.Close(ctx); !outcome.Released {
			return err
		}
		b.mu.Lock()
		b.forgetUseLocked(use)
		b.mu.Unlock()
	}
	return nil
}

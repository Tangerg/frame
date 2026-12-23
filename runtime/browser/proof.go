package browser

import (
	"context"
	"database/sql"
	"errors"
	"slices"

	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/runtime/sqlite"
	"github.com/Tangerg/frame/sdk/go"
	"github.com/samber/lo"
)

// Prove settles an exit that a Runtime states. The scope alone identifies the
// exit, so a repeat only finishes what an interrupted call left open. The
// execution may belong to an earlier Host, but never to another Realm.
func (b *Bridge) Prove(ctx context.Context, token string, exited ExitScope) error {
	session, err := b.anySession(token)
	if err != nil {
		return err
	}
	execution, err := b.store.Attempt(ctx, exited.ExecutionID)
	if errors.Is(err, sql.ErrNoRows) || err == nil && execution.Attempt.Realm != string(session.realm) {
		return framehost.ErrStaleBinding
	}
	if err != nil {
		return err
	}
	attempt := execution.Attempt
	if exited.UseID == "" {
		return b.releaseExecution(ctx, attempt, exited.proof(attempt))
	}
	use, err := b.store.Use(ctx, exited.UseID)
	if errors.Is(err, sql.ErrNoRows) || err == nil && use.Approval.ExecutionID != attempt.ID {
		return framehost.ErrStaleBinding
	}
	if err != nil {
		return err
	}
	return b.releaseUseTree(ctx, exited.UseID, attempt, exited.proof(attempt))
}

const (
	executionExitKind = "browser-execution"
	useExitKind       = "browser-use"
)

func (s ExitScope) proof(attempt framehost.Attempt) framehost.ExitProof {
	proof := framehost.ExitProof{AttemptID: attempt.ID, Realm: attempt.Realm, ExitID: attempt.ID, Kind: executionExitKind, Evidence: wireBytes(s)}
	if s.UseID != "" {
		proof.ExitID, proof.Kind = s.UseID, useExitKind
	}
	return proof
}

// A Use's actual exit covers the child range delegated through that original
// owner. Join in-flight child admissions before settling the range; an unknown
// child response cannot make a parent proof wait on itself forever.
func (b *Bridge) releaseUseTree(ctx context.Context, id string, attempt framehost.Attempt, proof framehost.ExitProof) error {
	for {
		b.mu.Lock()
		covered := make(map[string]bool)
		for _, use := range b.observeExitsLocked(id, attempt.ID) {
			covered[use.grant.ID] = true
		}
		pending := b.unfinishedLocked(func(operation *controlOperation) bool { return covered[operation.parentID] })
		b.mu.Unlock()
		if len(pending) == 0 {
			return b.settleUses(ctx, id, attempt, proof)
		}
		if err := awaitOperations(ctx, pending); err != nil {
			return err
		}
	}
}

// observeExitsLocked closes admission through the live Uses that root's exit
// covers and returns them.
func (b *Bridge) observeExitsLocked(root, executionID string) []*browserUse {
	parents := make(map[string]string)
	for id, use := range b.uses {
		if use.grant.Execution.ID == executionID {
			parents[id] = use.grant.ParentUseID
		}
	}
	var live []*browserUse
	for _, id := range delegated(root, parents) {
		use := b.uses[id]
		use.exitObserved = true
		live = append(live, use)
	}
	return live
}

// delegated lists root and every Use delegated through it, each one before the
// Uses it delegated itself. The empty root is the execution, which owns them
// all. A child enters through its parent's execution and settles first, so the
// parent of an open Use is always open too.
func delegated(root string, parents map[string]string) []string {
	children := make(map[string][]string, len(parents))
	for id, parent := range parents {
		children[parent] = append(children[parent], id)
	}
	covered := children[root]
	if _, open := parents[root]; open {
		covered = []string{root}
	}
	for next := 0; next < len(covered); next++ {
		covered = append(covered, children[covered[next]]...)
	}
	return covered
}

func (b *Bridge) unfinishedLocked(belongs func(*controlOperation) bool) []*controlOperation {
	var pending []*controlOperation
	for _, slot := range b.operations {
		if operation := slot.original; operation != nil && belongs(operation) && !operation.finished() {
			pending = append(pending, operation)
		}
	}
	return pending
}

func awaitOperations(ctx context.Context, operations []*controlOperation) error {
	for _, operation := range operations {
		if _, err := frame.AwaitCompletion(ctx, operation.done); err != nil {
			return err
		}
	}
	return nil
}

// settleUses releases the range that root's exit covers, children before their
// parents. A live Use settles its own durable protection. What stays open
// belongs to an earlier Host, which can no longer do so, or to a Use of this
// Host that never reached its Runtime.
func (b *Bridge) settleUses(ctx context.Context, root string, attempt framehost.Attempt, proof framehost.ExitProof) error {
	b.mu.Lock()
	live := b.observeExitsLocked(root, attempt.ID)
	b.mu.Unlock()
	for _, use := range slices.Backward(live) {
		if err := b.releaseUse(ctx, use); err != nil {
			return err
		}
	}
	records, err := b.store.UnsettledUses(ctx, attempt.ID)
	if err != nil {
		return err
	}
	owed := delegated(root, lo.SliceToMap(records, func(record sqlite.UseRecord) (string, string) {
		return record.Approval.ID, record.Approval.ParentID
	}))
	if len(owed) > 0 && attempt.Epoch == b.store.Epoch() {
		return frame.ErrUnconfirmedRelease
	}
	for _, id := range slices.Backward(owed) {
		if err := b.store.ReleaseRealmUse(ctx, id, proof); err != nil {
			return err
		}
	}
	return nil
}

func (b *Bridge) releaseUse(ctx context.Context, original *browserUse) error {
	if err := original.resource.ConfirmReleased(nil); err != nil {
		return err
	}
	// The proof can arrive after an initial unconfirmed close. Join that same
	// exit's terminal evidence before asking the Use to settle durable protection.
	if outcome, err := original.use.Lifetime().BeginClose(frame.ErrClosed).WaitReleased(ctx); !outcome.Released {
		return err
	}
	// Released cleanup diagnostics are retained by the original Close. They
	// do not turn confirmed release back into uncertainty.
	if outcome, err := original.use.Close(ctx); !outcome.Released {
		return err
	}
	b.mu.Lock()
	delete(b.uses, original.grant.ID)
	b.mu.Unlock()
	return nil
}

// releaseExecution settles an execution from its exit proof: its in-flight
// operations, its Host instance, every Use it served and finally its durable
// attempt. One that was never admitted ran nothing, so the Host's own exit
// settles it, and the fence keeps a delayed admission from starting it.
func (b *Bridge) releaseExecution(ctx context.Context, attempt framehost.Attempt, proof framehost.ExitProof) error {
	b.mu.Lock()
	entry := b.executionForAttemptLocked(attempt)
	if entry != nil {
		b.fenceLocked(entry)
	}
	unadmitted := entry != nil && !entry.runtimeOwnsExit()
	pending := b.unfinishedLocked(func(operation *controlOperation) bool { return operation.execution == attempt.ID })
	b.mu.Unlock()
	if unadmitted {
		return b.retireExecution(ctx, entry)
	}
	// A request that crossed the boundary before this exact exit may still be
	// registering its original Use. Join it before settling them.
	if err := awaitOperations(ctx, pending); err != nil {
		return err
	}
	if entry != nil {
		if err := b.config.Host.RetireInstance(ctx, attempt.ID); err != nil && !errors.Is(err, framehost.ErrUnavailable) {
			return err
		}
	}
	if err := b.settleUses(ctx, "", attempt, proof); err != nil {
		return err
	}
	if err := b.store.ReleaseAttempt(ctx, proof); err != nil {
		return err
	}
	if entry == nil {
		return nil
	}
	if err := entry.resource.ConfirmReleased(nil); err != nil {
		return err
	}
	b.mu.Lock()
	b.removeExecutionLocked(entry)
	b.mu.Unlock()
	return nil
}

func (b *Bridge) executionForAttemptLocked(attempt framehost.Attempt) *browserExecution {
	if session := b.sessions.get(framehost.RealmID(attempt.Realm)); session != nil {
		return session.executions[attempt.ID]
	}
	return nil
}

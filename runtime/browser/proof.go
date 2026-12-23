package browser

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"slices"

	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/runtime/sqlite"
	"github.com/Tangerg/frame/sdk/go"
	"github.com/Tangerg/frame/sdk/go/value"
	"github.com/samber/lo"
)

// Prove acknowledges an actual original exit only after its evidence and every
// affected durable protection have settled. An exact replay must finish any
// interrupted projection cleanup without creating another exit.
func (b *Bridge) Prove(ctx context.Context, token string, proof CloseProof) (ProofAcknowledgement, error) {
	session, err := b.anySession(token)
	if err != nil {
		return ProofAcknowledgement{}, err
	}
	if !proof.claims(session.realm, b.authority) {
		return ProofAcknowledgement{}, frame.ErrInvalid
	}
	encoded, err := marshalControl(proof)
	if err != nil {
		return ProofAcknowledgement{}, err
	}
	attempt, err := b.provenAttempt(ctx, session, proof)
	if err != nil {
		return ProofAcknowledgement{}, err
	}
	prior, err := b.store.ExitProof(ctx, attempt.ID, proof.CloseID)
	if err == nil && !bytes.Equal(prior, encoded) {
		return ProofAcknowledgement{}, sqlite.ErrConflict
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return ProofAcknowledgement{}, err
	}
	ack := ProofAcknowledgement{CloseID: proof.CloseID, Recorded: true, Authority: b.authority}
	if err == nil && proof.ScopeKind == PublicationScope {
		return ack, nil
	}
	scope, err := b.bindProofScope(ctx, session, attempt, proof)
	if err != nil {
		return ProofAcknowledgement{}, err
	}
	if err := b.store.RecordExitProof(ctx, attempt.ID, scope, proof.CloseID, encoded); err != nil {
		return ProofAcknowledgement{}, err
	}
	switch proof.ScopeKind {
	case UseScope:
		err = b.releaseUseTree(ctx, proof.UseID, attempt, proof.exitProof(encoded))
	case ExecutionScope:
		err = b.releaseExecution(ctx, attempt, proof.exitProof(encoded))
	}
	if err != nil {
		return ProofAcknowledgement{}, err
	}
	return ack, nil
}

// proofKindPrefix qualifies a browser exit proof by the scope it releases.
const proofKindPrefix = "browser-"

// claims reports whether the proof is a well-formed confirmed exit addressed to
// this Realm and authority epoch. Only released evidence may settle protection.
func (p CloseProof) claims(realm framehost.RealmID, authority Authority) bool {
	return p.Realm == realm && p.Authority.ID == authority.ID && frame.ValidName(p.CloseID) &&
		p.Status == frame.ResourceReleased && !hasDuplicate(p.Instances)
}

func (p CloseProof) exitKind() string { return proofKindPrefix + string(p.ScopeKind) }

func (p CloseProof) exitProof(encoded []byte) framehost.ExitProof {
	return framehost.ExitProof{AttemptID: p.Execution.ID, Realm: string(p.Realm), ExitID: p.CloseID, Kind: p.exitKind(), Evidence: encoded}
}

func (b *Bridge) provenAttempt(ctx context.Context, session *realmSession, proof CloseProof) (framehost.Attempt, error) {
	b.mu.Lock()
	entry := session.executions[proof.Execution.ID]
	unadmitted := entry != nil && !entry.runtimeOwnsExit()
	b.mu.Unlock()
	if unadmitted {
		return framehost.Attempt{}, framehost.ErrStaleBinding
	}
	record, err := b.store.Attempt(ctx, proof.Execution.ID)
	if errors.Is(err, sql.ErrNoRows) {
		return framehost.Attempt{}, framehost.ErrUnavailable
	}
	if err != nil {
		return framehost.Attempt{}, err
	}
	attempt := record.Attempt
	if isUnadmittedRecord(record) || !matchesAttempt(attempt, proof.Authority, session.realm, proof.Execution, proof.ScopeRef) {
		return framehost.Attempt{}, framehost.ErrStaleBinding
	}
	return attempt, nil
}

func (b *Bridge) bindProofScope(ctx context.Context, session *realmSession, attempt framehost.Attempt, proof CloseProof) (string, error) {
	scope := string(proof.ScopeKind)
	switch proof.ScopeKind {
	case ExecutionScope:
		if proof.UseID != "" || proof.PublicationOperationID != "" || len(proof.Instances) != 1 || proof.Instances[0] != attempt.ID {
			return "", frame.ErrInvalid
		}
		return scope, nil
	case UseScope:
		if proof.UseID == "" || proof.PublicationOperationID != "" {
			return "", frame.ErrInvalid
		}
		if err := b.bindProofUse(ctx, session, attempt, proof); err != nil {
			return "", err
		}
		return scope + ":" + proof.UseID, nil
	case PublicationScope:
		if !frame.ValidName(proof.PublicationOperationID) || proof.UseID != "" || len(proof.Instances) != 1 || proof.Instances[0] != attempt.ID {
			return "", frame.ErrInvalid
		}
		// A caller-chosen operation may already occupy the entire name budget.
		return "publication-operation:" + value.Hash([]byte(proof.PublicationOperationID)).String(), b.bindProofPublication(ctx, session, attempt, proof.PublicationOperationID)
	default:
		return "", frame.ErrInvalid
	}
}

func (b *Bridge) bindProofUse(ctx context.Context, session *realmSession, attempt framehost.Attempt, proof CloseProof) error {
	record, err := b.store.Use(ctx, proof.UseID)
	if errors.Is(err, sql.ErrNoRows) {
		return framehost.ErrStaleBinding
	}
	if err != nil {
		return err
	}
	approval := record.Approval
	if approval.ExecutionID != attempt.ID || approval.Realm != session.realm || approval.Epoch != attempt.Epoch || approval.Scope != attempt.Scope || approval.ScopeGeneration != attempt.ScopeGeneration || !lo.ElementsMatch(approval.Instances, proof.Instances) {
		return framehost.ErrStaleBinding
	}
	return nil
}

func (b *Bridge) bindProofPublication(ctx context.Context, session *realmSession, attempt framehost.Attempt, operationID string) error {
	// A reconstructed authority has no catalog or publication receipts from the
	// old epoch. Its observation records evidence only for the original attempt.
	if attempt.Epoch != b.store.Epoch() {
		return nil
	}
	result, err := b.publicationForCleanup(ctx, session.realm, operationID)
	if err != nil {
		return err
	}
	if result.Publication == nil || result.Publication.Object.Export.InstanceID != attempt.ID {
		return framehost.ErrStaleBinding
	}
	if _, err := b.config.Host.Publication(attempt.ID, operationID); !errors.Is(err, framehost.ErrUnavailable) {
		return errors.Join(framehost.ErrStaleBinding, err)
	}
	return nil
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

// releaseExecution settles an admitted execution from its exit proof: its
// in-flight operations, its Host instance, every Use it served and finally
// its durable attempt.
func (b *Bridge) releaseExecution(ctx context.Context, attempt framehost.Attempt, proof framehost.ExitProof) error {
	b.mu.Lock()
	entry := b.executionForAttemptLocked(attempt)
	if entry != nil {
		b.fenceLocked(entry)
	}
	pending := b.unfinishedLocked(func(operation *controlOperation) bool { return operation.execution == attempt.ID })
	b.mu.Unlock()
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

// An unavailable validation does not prove that the original authority ended.
// Only an observed stale or closed owner permits sealing the Realm.
func (b *Bridge) revalidate(ctx context.Context, session *realmSession, request ReconnectRequest) ([]*browserExecution, bool, error) {
	if err := frame.ContextError(ctx); err != nil {
		return nil, false, err
	}
	entries, current := b.reportedExecutions(session, request)
	if !current {
		return nil, false, nil
	}
	for _, entry := range entries {
		err := entry.setup.ValidateCurrent(ctx)
		switch {
		case err == nil:
		case frame.ContextError(ctx) != nil || errors.Is(err, framehost.ErrRecoveryRequired):
			return nil, false, err
		case errors.Is(err, framehost.ErrStaleBinding), errors.Is(err, frame.ErrClosed), errors.Is(err, framehost.ErrFenced):
			return nil, false, nil
		default:
			return nil, false, err
		}
	}
	return entries, true, nil
}

func (b *Bridge) reportedExecutions(session *realmSession, request ReconnectRequest) ([]*browserExecution, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if session.sealed || request.Authority != b.authority {
		return nil, false
	}
	entries := make([]*browserExecution, 0, len(request.Executions))
	for _, execution := range request.Executions {
		entry := session.executions[execution.ID]
		if !entry.serves(execution) {
			return nil, false
		}
		entries = append(entries, entry)
	}
	return entries, true
}

func (b *Bridge) Reconnect(ctx context.Context, token string, request ReconnectRequest) (ReconnectResult, error) {
	session, err := b.anySession(token)
	if err != nil {
		return ReconnectResult{}, err
	}
	if request.Realm != session.realm || request.Authority.ID != b.authority.ID || len(request.Executions) > b.config.MaxPending {
		return ReconnectResult{}, frame.ErrInvalid
	}
	result := ReconnectResult{Authority: b.authority, Realm: session.realm, Mode: Revalidated, Executions: []RevalidatedExecution{}}
	entries, revalidated, err := b.revalidate(ctx, session, request)
	if err != nil {
		return ReconnectResult{}, err
	}
	if !revalidated {
		if err := b.SealRealm(ctx, token); err != nil {
			return ReconnectResult{}, err
		}
		result.Mode = CleanupOnly
		return result, nil
	}
	result.Executions = lo.Map(entries, func(entry *browserExecution, _ int) RevalidatedExecution {
		return RevalidatedExecution{Execution: entry.plan.Execution, ScopeRef: entry.plan.ScopeRef}
	})
	return result, nil
}

func hasDuplicate(values []string) bool {
	seen := make(map[string]bool, len(values))
	for _, value := range values {
		if value == "" || seen[value] {
			return true
		}
		seen[value] = true
	}
	return false
}

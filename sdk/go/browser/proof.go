package browser

import (
	"bytes"
	"context"
	"database/sql"
	"errors"

	"github.com/Tangerg/frame/sdk/go"
	framehost "github.com/Tangerg/frame/sdk/go/host"
	"github.com/Tangerg/frame/sdk/go/sqlite"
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
	if err := b.checkRequest(proveMethod, proof); err != nil {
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
		err = b.releaseUseTree(ctx, session.realm, proof.UseID, attempt, proof.exitProof(encoded))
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
func (p CloseProof) claims(realm Realm, authority Authority) bool {
	return p.Realm == realm && p.Authority.ID == authority.ID && frame.ValidName(p.CloseID) &&
		p.Status == frame.ResourceReleased && !hasDuplicate(p.Instances)
}

func (p CloseProof) exitKind() string { return proofKindPrefix + string(p.ScopeKind) }

func (p CloseProof) exitProof(encoded []byte) framehost.ExitProof {
	return framehost.ExitProof{AttemptID: p.Execution.ID, Realm: string(p.Realm.HostRealm()), ExitID: p.CloseID, Kind: p.exitKind(), Evidence: encoded}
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
	if approval.ExecutionID != attempt.ID || approval.Realm != session.realm.HostRealm() || approval.Epoch != attempt.Epoch || approval.Scope != attempt.Scope || approval.ScopeGeneration != attempt.ScopeGeneration || !lo.ElementsMatch(approval.Instances, proof.Instances) {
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
// owner. Join in-flight child admissions before taking the durable closure; an
// unknown child response cannot make a parent proof wait on itself forever.
func (b *Bridge) releaseUseTree(ctx context.Context, realm Realm, id string, attempt framehost.Attempt, proof framehost.ExitProof) error {
	covered := map[string]bool{id: true}
	joined := make(map[*controlOperation]bool)
	for {
		b.mu.Lock()
		var delegations useDelegations
		for _, live := range b.uses {
			grant := live.grant
			delegations.add(grant.ParentUseID, grant.ID, grant.Execution.ID == attempt.ID && grant.Realm == realm)
		}
		if err := delegations.cover(covered); err != nil {
			b.mu.Unlock()
			return err
		}
		// A child can finish and leave the operation journal while SQLite is read.
		// Fence its live owner first, then join admissions before taking that read.
		b.observeUseExitsLocked(covered)
		pending := b.unjoinedLocked(joined, func(operation *controlOperation) bool { return covered[operation.parentID] })
		b.mu.Unlock()
		if len(pending) == 0 {
			break
		}
		if err := awaitOperations(ctx, pending); err != nil {
			return err
		}
	}
	records, err := b.store.ExecutionUses(ctx, attempt.ID)
	if err != nil {
		return err
	}
	var delegations useDelegations
	for _, record := range records {
		approval := record.Approval
		delegations.add(approval.ParentID, approval.ID, approval.ExecutionID == attempt.ID && approval.Realm == framehost.RealmID(attempt.Realm))
	}
	if err := delegations.cover(covered); err != nil {
		return err
	}
	return b.releaseCovered(ctx, covered, records, attempt, proof)
}

type useDelegation struct {
	id            string
	next          int
	sameExecution bool
}

// One-based positions link each parent's children in a single slice. Zero
// ends the list, so wide and deep trees need no allocation per parent.
type useDelegations struct {
	children map[string]int
	edges    []useDelegation
}

func (d *useDelegations) add(parentID, id string, sameExecution bool) {
	if parentID == "" {
		return
	}
	if d.children == nil {
		d.children = make(map[string]int)
	}
	d.edges = append(d.edges, useDelegation{id: id, next: d.children[parentID], sameExecution: sameExecution})
	d.children[parentID] = len(d.edges)
}

func (d *useDelegations) cover(covered map[string]bool) error {
	if len(d.edges) == 0 {
		return nil
	}
	// Some covered parents may already have left the live view between joins.
	pending := make([]string, 0, len(covered))
	for id := range covered {
		pending = append(pending, id)
	}
	for len(pending) > 0 {
		last := len(pending) - 1
		parentID := pending[last]
		pending = pending[:last]
		for child := d.children[parentID]; child != 0; {
			delegation := d.edges[child-1]
			child = delegation.next
			if covered[delegation.id] {
				continue
			}
			if !delegation.sameExecution {
				return framehost.ErrStaleBinding
			}
			covered[delegation.id] = true
			pending = append(pending, delegation.id)
		}
	}
	return nil
}

func (b *Bridge) observeUseExitsLocked(uses map[string]bool) {
	for id := range uses {
		if live := b.uses[id]; live != nil {
			live.exitObserved = true
		}
	}
}

// unjoinedLocked returns the live operations selected by belongs that have not
// been joined yet, and marks them joined.
func (b *Bridge) unjoinedLocked(joined map[*controlOperation]bool, belongs func(*controlOperation) bool) []*controlOperation {
	var pending []*controlOperation
	for _, slot := range b.operations {
		if operation := slot.original; operation != nil && belongs(operation) && !joined[operation] {
			joined[operation] = true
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

// releaseCovered confirms every live resource first, so a parent Use can then
// join its children regardless of the order of the durable records.
func (b *Bridge) releaseCovered(ctx context.Context, covered map[string]bool, records []sqlite.UseRecord, attempt framehost.Attempt, proof framehost.ExitProof) error {
	b.mu.Lock()
	b.observeUseExitsLocked(covered)
	originals := make(map[string]*browserUse)
	for id := range covered {
		if live := b.uses[id]; live != nil {
			originals[id] = live
		}
	}
	b.mu.Unlock()
	for _, original := range originals {
		if err := original.resource.ConfirmReleased(nil); err != nil {
			return err
		}
	}
	for _, record := range records {
		if covered[record.Approval.ID] {
			if err := b.settleUse(ctx, record, originals[record.Approval.ID], attempt, proof); err != nil {
				return err
			}
		}
	}
	return nil
}

func (b *Bridge) settleUse(ctx context.Context, record sqlite.UseRecord, original *browserUse, attempt framehost.Attempt, proof framehost.ExitProof) error {
	id := record.Approval.ID
	if original != nil {
		// The proof can arrive after an initial unconfirmed close. Join that same
		// exit's terminal evidence before asking the Use to settle durable protection.
		if outcome, err := original.use.Lifetime().BeginClose(frame.ErrClosed).WaitReleased(ctx); !outcome.Released {
			return errors.Join(frame.ErrUnconfirmedRelease, err)
		}
		outcome, err := original.use.Close(ctx)
		if !outcome.Released {
			return errors.Join(frame.ErrUnconfirmedRelease, err)
		}
		b.mu.Lock()
		delete(b.uses, id)
		b.mu.Unlock()
		// Released cleanup diagnostics are retained by the original Close. They
		// do not turn confirmed release back into uncertainty.
		return nil
	}
	if record.Released() {
		return nil
	}
	if attempt.Epoch == b.store.Epoch() {
		return frame.ErrUnconfirmedRelease
	}
	return b.store.ReleaseRealmUse(ctx, id, proof)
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
	pending := b.unjoinedLocked(make(map[*controlOperation]bool), func(operation *controlOperation) bool { return operation.execution == attempt.ID })
	b.mu.Unlock()
	// A request that crossed the boundary before this exact exit may still be
	// registering its original Use. Join it before reading the durable set.
	if err := awaitOperations(ctx, pending); err != nil {
		return err
	}
	if entry != nil {
		if err := b.config.Host.RetireInstance(ctx, attempt.ID); err != nil && !errors.Is(err, framehost.ErrUnavailable) {
			return err
		}
	}
	records, err := b.store.ExecutionUses(ctx, attempt.ID)
	if err != nil {
		return err
	}
	served := make(map[string]bool, len(records))
	for _, record := range records {
		if record.Approval.ExecutionID == attempt.ID && record.Approval.Realm == framehost.RealmID(attempt.Realm) {
			served[record.Approval.ID] = true
		}
	}
	if err := b.releaseCovered(ctx, served, records, attempt, proof); err != nil {
		return err
	}
	if err := b.store.ReleaseAttempt(ctx, proof); err != nil {
		return err
	}
	if entry != nil {
		if err := entry.resource.ConfirmReleased(nil); err != nil {
			return err
		}
	}
	b.mu.Lock()
	b.forgetExecutionLocked(attempt, entry)
	b.mu.Unlock()
	return nil
}

func (b *Bridge) forgetExecutionLocked(attempt framehost.Attempt, entry *browserExecution) {
	for id, use := range b.uses {
		if use.grant.Execution.ID == attempt.ID {
			delete(b.uses, id)
		}
	}
	if entry != nil {
		b.removeExecutionLocked(entry)
	}
}

func (b *Bridge) executionForAttemptLocked(attempt framehost.Attempt) *browserExecution {
	if session := b.sessions.get(framehost.RealmID(attempt.Realm)); session != nil {
		return session.executions[attempt.ID]
	}
	return nil
}

// An unavailable validation does not prove that the original authority ended.
// Only an observed stale or closed owner permits sealing the Realm.
func (b *Bridge) revalidate(ctx context.Context, token string, session *realmSession, request ReconnectRequest) ([]*browserExecution, bool, error) {
	if err := frame.ContextError(ctx); err != nil {
		return nil, false, err
	}
	entries, current := b.reportedExecutions(session, request)
	if !current {
		return nil, false, nil
	}
	for _, entry := range entries {
		err := b.validateCurrentPlan(ctx, token, entry.plan)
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
	if err := b.checkRequest(reconnectMethod, request); err != nil {
		return ReconnectResult{}, err
	}
	session, err := b.anySession(token)
	if err != nil {
		return ReconnectResult{}, err
	}
	if request.Realm != session.realm || request.Authority.ID != b.authority.ID || len(request.Executions) > b.config.MaxPending {
		return ReconnectResult{}, frame.ErrInvalid
	}
	result := ReconnectResult{Authority: b.authority, Realm: session.realm, Mode: Revalidated, Executions: []RevalidatedExecution{}}
	entries, revalidated, err := b.revalidate(ctx, token, session, request)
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
	if err := b.checkResponse(result); err != nil {
		return ReconnectResult{}, err
	}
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

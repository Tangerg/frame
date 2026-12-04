package browser

import (
	"context"
	"errors"
	"fmt"
	"strconv"

	"github.com/Tangerg/frame/sdk/go"
	framehost "github.com/Tangerg/frame/sdk/go/host"
)

// Publish retains the original operation before asking the sole Host catalog
// owner to publish. Repeating a request observes that operation, never another
// object or another membership.
func (b *Bridge) Publish(ctx context.Context, token string, request PublicationRequest) (out PublicationResult, returned error) {
	if err := b.checkRequest(publishMethod, request); err != nil {
		return PublicationResult{}, err
	}
	session, err := b.liveSession(token)
	if err != nil {
		return PublicationResult{}, err
	}
	if !frame.ValidName(request.OperationID) || request.Authority != b.authority || request.Realm != session.realm {
		return PublicationResult{}, frame.ErrInvalid
	}
	digest, err := requestDigest(request)
	if err != nil {
		return PublicationResult{}, err
	}
	identity := controlRequestIdentity{Kind: publishOperation, Realm: session.realm, Digest: digest}
	operation, replay, err := b.begin(ctx, request.OperationID, identity, func(operation *controlOperation) error {
		entry := b.executions.get(request.Execution.ID)
		if session.sealed || !entry.serves(session.realm, request.Execution) || !entry.hasReady() {
			return framehost.ErrUnavailable
		}
		if !request.Object.membershipOf(entry.plan) {
			return frame.ErrContractMismatch
		}
		if err := b.checkPublicationCapacity(entry.plan, request); err != nil {
			return err
		}
		operation.execution = request.Execution.ID
		return nil
	})
	if err != nil {
		return PublicationResult{}, err
	}
	if replay {
		return operation.replayPublication(ctx)
	}
	// A metadata decoder may panic or exit this goroutine before producing a
	// result. Only a completed publication can replace this failure.
	returned = fmt.Errorf("%w: publication interrupted", framehost.ErrUnavailable)
	defer func() { returned = b.finish(ctx, operation, returned) }()
	if err := b.reserveReceipt(ctx, operation); err != nil {
		return PublicationResult{}, err
	}
	published, err := b.publishObject(ctx, request)
	var problem string
	if err != nil {
		// Host publishes synchronously inside admission. Its errors prove that this
		// command did not publish, even when the transport's context was cancelled.
		problem = classifyProblem(err).message
	}
	b.mu.Lock()
	if problem != "" {
		operation.rejectPublication(problem)
	} else {
		operation.acceptPublication(Publication{ID: published.ID, OperationID: operation.id, Revision: strconv.FormatUint(published.Revision, 10), Object: request.Object})
	}
	b.mu.Unlock()
	return operation.publicationResult()
}

func (o ObjectRef) membershipOf(plan LocalPlan) bool {
	return o.validIn(plan.Execution.ID) &&
		o.Export.Contract.Kind == framehost.PointKind && plan.Unit.declaresContract(o.Export.Contract)
}

func (b *Bridge) publishObject(ctx context.Context, request PublicationRequest) (framehost.Publication, error) {
	metadata, err := b.config.Host.PrepareMetadata(request.Object.Export.Contract, []byte(request.MetadataJSON))
	if err != nil {
		return framehost.Publication{}, err
	}
	prepared, err := b.config.Host.PreparePublication(ctx, request.Object.Export.InstanceID, framehost.ExportValue{
		Name: request.Object.Export.Name, Contract: request.Object.Export.Contract,
		Metadata: metadata, Value: Object{Reference: request.Object},
	})
	if err != nil {
		return framehost.Publication{}, err
	}
	return b.config.Host.Publish(ctx, request.OperationID, prepared)
}

func (b *Bridge) Publication(ctx context.Context, token, operationID string) (PublicationResult, error) {
	session, err := b.anySession(token)
	if err != nil {
		return PublicationResult{}, err
	}
	b.mu.Lock()
	operation, err := b.operationLocked(ctx, operationID)
	if err != nil {
		b.mu.Unlock()
		return PublicationResult{}, err
	}
	if operation == nil || operation.Kind != publishOperation || operation.Realm != session.realm {
		b.mu.Unlock()
		return PublicationResult{Decision: Unknown}, nil
	}
	b.mu.Unlock()
	return operation.replayPublication(ctx)
}

func (b *Bridge) Withdraw(ctx context.Context, token string, request Withdrawal) (DecisionResult, error) {
	session, err := b.anySession(token)
	if err != nil {
		return DecisionResult{}, err
	}
	if request.Authority != b.authority || !frame.ValidName(request.OperationID) {
		return DecisionResult{}, frame.ErrInvalid
	}
	if err := frame.ContextError(ctx); err != nil {
		return rejectedDecision(classifyProblem(err).message), nil
	}
	result, err := b.publicationForCleanup(ctx, session.realm, request.OperationID)
	if err != nil {
		return DecisionResult{}, err
	}
	if result.Publication == nil {
		return DecisionResult{Decision: result.Decision, Problem: result.Problem}, nil
	}
	original := result.Publication
	live, err := b.config.Host.Publication(original.Object.Export.InstanceID, original.OperationID)
	if errors.Is(err, framehost.ErrUnavailable) {
		return DecisionResult{Decision: Accepted}, nil
	}
	if err != nil || live.ID != original.ID {
		return DecisionResult{}, errors.Join(framehost.ErrStaleBinding, err)
	}
	err = b.config.Host.Withdraw(ctx, live.ID)
	if err != nil && !errors.Is(err, framehost.ErrUnavailable) {
		return rejectedDecision(classifyProblem(err).message), nil
	}
	return DecisionResult{Decision: Accepted}, nil
}

// Cleanup observes an existing result even when every admission slot is in use.
// Until the receipt commits, its original operation owns the same decision.
func (b *Bridge) publicationForCleanup(ctx context.Context, realm Realm, id string) (PublicationResult, error) {
	b.mu.Lock()
	if slot := b.operations[id]; slot != nil && slot.original != nil {
		publication, err := slot.original.publicationIn(realm)
		b.mu.Unlock()
		return publication, err
	}
	b.mu.Unlock()
	operation, err := b.readReceipt(ctx, id)
	if err != nil {
		return PublicationResult{}, err
	}
	return operation.publicationIn(realm)
}

func (o *controlOperation) publicationIn(realm Realm) (PublicationResult, error) {
	if o == nil || o.Kind != publishOperation {
		return PublicationResult{Decision: Unknown}, nil
	}
	if o.Realm != realm {
		return PublicationResult{}, framehost.ErrFenced
	}
	if o.result == nil {
		return PublicationResult{Decision: Unknown}, nil
	}
	return o.publicationResult()
}

package browser

import (
	"context"
	"github.com/Tangerg/frame/sdk/go"
	framehost "github.com/Tangerg/frame/sdk/go/host"
	"github.com/Tangerg/frame/sdk/go/sqlite"
)

// A completed command owns one business result. Receipt delivery may still be
// unconfirmed, but it cannot replace that result or initiate another command.
type operationResult interface{ controlResult() }

type acquiredUse struct{ grant UseGrant }
type publishedObject struct{ publication Publication }
type publicationRefusal struct{ problem string }
type completedSnapshot struct{}
type failedOperation struct{ cause error }

func (acquiredUse) controlResult()        {}
func (publishedObject) controlResult()    {}
func (publicationRefusal) controlResult() {}
func (completedSnapshot) controlResult()  {}
func (failedOperation) controlResult()    {}

func (o *controlOperation) acceptGrant(grant UseGrant) {
	if o.result != nil || (o.Kind != acquireOperation && o.Kind != acquirePlanOperation) {
		panic("browser: acquisition result already settled or wrong operation kind")
	}
	o.result = acquiredUse{grant: grant}
}

func (o *controlOperation) acceptPublication(publication Publication) {
	if o.result != nil || o.Kind != publishOperation {
		panic("browser: publication result already settled or wrong operation kind")
	}
	o.result = publishedObject{publication: publication}
}

func (o *controlOperation) rejectPublication(problem string) {
	if o.result != nil || o.Kind != publishOperation || problem == "" {
		panic("browser: publication refusal already settled or invalid")
	}
	o.result = publicationRefusal{problem: problem}
}

func (o *controlOperation) conclude(failure error) error {
	if o.result != nil {
		return failure
	}
	if failure == nil {
		switch o.Kind {
		case snapshotOperation, closeSnapshotOperation:
			o.result = completedSnapshot{}
			return nil
		default:
			failure = unknownControlFailure()
		}
	}
	o.result = failedOperation{cause: failure}
	return failure
}

func (o *controlOperation) replayGrant(ctx context.Context) (UseGrant, error) {
	if _, err := frame.AwaitCompletion(ctx, o.done); err != nil {
		return UseGrant{}, err
	}
	return o.grantResult()
}

func (o *controlOperation) grantResult() (UseGrant, error) {
	switch result := o.result.(type) {
	case acquiredUse:
		return result.grant.detached(), nil
	case failedOperation:
		return UseGrant{}, result.cause
	default:
		return UseGrant{}, framehost.ErrUnavailable
	}
}

func (o *controlOperation) replayPublication(ctx context.Context) (PublicationResult, error) {
	if _, err := frame.AwaitCompletion(ctx, o.done); err != nil {
		return PublicationResult{}, err
	}
	return o.publicationResult()
}

func (o *controlOperation) publicationResult() (PublicationResult, error) {
	switch result := o.result.(type) {
	case publishedObject:
		return PublicationResult{Decision: Accepted, Publication: &result.publication}, nil
	case publicationRefusal:
		return PublicationResult{Decision: Rejected, Problem: result.problem}, nil
	case failedOperation:
		return PublicationResult{}, result.cause
	default:
		return PublicationResult{}, framehost.ErrUnavailable
	}
}

func (o *controlOperation) snapshotResult() error {
	switch result := o.result.(type) {
	case failedOperation:
		return result.cause
	case completedSnapshot:
		if o.Kind == closeSnapshotOperation {
			return frame.ErrClosed
		}
		return nil
	default:
		return framehost.ErrUnavailable
	}
}

func (o *controlOperation) receipt() controlReceipt {
	receipt := controlReceipt{controlRequestIdentity: o.controlRequestIdentity}
	switch result := o.result.(type) {
	case acquiredUse:
		grant := result.grant.detached()
		grant.ApprovalToken = ""
		receipt.Grant = &grant
	case publishedObject, publicationRefusal:
		publication, _ := o.publicationResult()
		receipt.Publication = &publication
	case failedOperation:
		receipt.Failures = captureReceiptFailures(result.cause)
	}
	return receipt
}

func (r controlReceipt) result(id string, key *realmSigner) (operationResult, error) {
	if !frame.ValidName(id) || !frame.ValidName(r.Realm.ID) || !frame.ValidName(r.Realm.Epoch) {
		return nil, sqlite.ErrConflict
	}
	switch r.Kind {
	case acquireOperation, acquirePlanOperation, publishOperation, snapshotOperation, closeSnapshotOperation:
	default:
		return nil, sqlite.ErrConflict
	}
	if len(r.Failures) != 0 {
		return r.failure()
	}
	switch r.Kind {
	case acquireOperation, acquirePlanOperation:
		return r.acquired(id, key)
	case publishOperation:
		return r.published(id)
	default:
		if r.Grant != nil || r.Publication != nil {
			return nil, sqlite.ErrConflict
		}
		return completedSnapshot{}, nil
	}
}

func (r controlReceipt) failure() (operationResult, error) {
	if r.Grant != nil || r.Publication != nil {
		return nil, sqlite.ErrConflict
	}
	failure, err := restoreControlFailure(r.Failures)
	if err != nil {
		return nil, err
	}
	return failedOperation{cause: failure}, nil
}

// acquired reissues the approval token from the original key; the archived
// receipt never stores it.
func (r controlReceipt) acquired(id string, key *realmSigner) (operationResult, error) {
	if r.Grant == nil || r.Publication != nil || r.Grant.Realm != r.Realm || r.Grant.OperationID != id || !frame.ValidName(r.Grant.ID) || r.Grant.ApprovalToken != "" {
		return nil, sqlite.ErrConflict
	}
	grant := r.Grant.detached()
	grant.ApprovalToken = key.approval(grant.ID)
	return acquiredUse{grant: grant}, nil
}

func (r controlReceipt) published(id string) (operationResult, error) {
	if r.Publication == nil || r.Grant != nil {
		return nil, sqlite.ErrConflict
	}
	switch r.Publication.Decision {
	case Accepted:
		publication := r.Publication.Publication
		if publication == nil || publication.OperationID != id || !frame.ValidName(publication.ID) ||
			!publication.Object.validIn(publication.Object.Export.InstanceID) || publication.Object.Export.Contract.Kind != framehost.PointKind || r.Publication.Problem != "" {
			return nil, sqlite.ErrConflict
		}
		return publishedObject{publication: *publication}, nil
	case Rejected:
		if r.Publication.Publication != nil || r.Publication.Problem == "" {
			return nil, sqlite.ErrConflict
		}
		return publicationRefusal{problem: r.Publication.Problem}, nil
	default:
		return nil, sqlite.ErrConflict
	}
}

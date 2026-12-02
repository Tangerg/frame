package browser

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"

	"github.com/Tangerg/frame"
	framehost "github.com/Tangerg/frame/host"
	"github.com/Tangerg/frame/sqlite"
	"github.com/Tangerg/frame/value"
)

// operationKind names a mutating control operation. Receipts retain it, so
// its values are part of the persisted operation identity.
type operationKind string

const (
	acquireOperation       operationKind = "acquire"
	acquirePlanOperation   operationKind = "acquirePlan"
	snapshotOperation      operationKind = "snapshot"
	closeSnapshotOperation operationKind = "closeSnapshot"
	publishOperation       operationKind = "publish"
)

// controlRequestIdentity is what a repeated operation ID must match: the same
// kind of request, from the same Realm, with the same canonical content.
type controlRequestIdentity struct {
	Kind   operationKind `json:"kind"`
	Realm  Realm         `json:"realm"`
	Digest value.Digest  `json:"digest"`
}

// The immutable business result and the original receipt reservation have
// separate owners. done joins the first archive attempt, including uncertainty.
type controlOperation struct {
	controlRequestIdentity
	id                 string
	execution          string
	parentID           string
	result             operationResult
	done               chan struct{}
	receiptReservation *sqlite.ReceiptReservation
}

var errRealmSealed = fmt.Errorf("%w: realm sealed", framehost.ErrFenced)

// begin returns the operation that owns id. A repeated request observes its
// original operation without admission; a new one is admitted by admitLocked,
// which runs with b.mu held, and must be concluded through finish.
func (b *Bridge) begin(ctx context.Context, id string, request controlRequestIdentity, admitLocked func(*controlOperation) error) (operation *controlOperation, replay bool, err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	original, err := b.operationLocked(ctx, id)
	if err != nil {
		return nil, false, err
	}
	if original != nil {
		if err := request.admitReplay(original.controlRequestIdentity); err != nil {
			return nil, false, err
		}
		return original, true, nil
	}
	operation = &controlOperation{id: id, controlRequestIdentity: request, done: make(chan struct{})}
	if err := admitLocked(operation); err != nil {
		return nil, false, err
	}
	b.operations[id] = &operationSlot{original: operation}
	return operation, false, nil
}

func (request controlRequestIdentity) admitReplay(original controlRequestIdentity) error {
	if request.Kind == snapshotOperation || request.Kind == closeSnapshotOperation {
		if original.Realm != request.Realm {
			return framehost.ErrFenced
		}
		// Closing and capturing observe the same lease identity. A close can
		// claim that identity before a delayed capture reaches the Bridge.
		if original.Kind == closeSnapshotOperation ||
			request.Kind == closeSnapshotOperation && original.Kind == snapshotOperation {
			return nil
		}
	}
	if original != request {
		return sqlite.ErrConflict
	}
	return nil
}

func (b *Bridge) finish(ctx context.Context, operation *controlOperation, failure error) error {
	failure = captureControlFailure(failure)
	b.mu.Lock()
	failure = operation.conclude(failure)
	b.mu.Unlock()
	defer close(operation.done)
	if err := operation.archive(context.WithoutCancel(ctx)); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return errors.Join(failure, sqlite.ErrIndeterminate, err)
	}
	b.mu.Lock()
	delete(b.operations, operation.id)
	b.mu.Unlock()
	return failure
}

type controlReceipt struct {
	controlRequestIdentity
	Publication *PublicationResult `json:"publication,omitempty"`
	Grant       *UseGrant          `json:"grant,omitempty"`
	Failures    []string           `json:"failures"`
}

func (o *controlOperation) wait(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return frame.ContextError(ctx)
	case <-o.done:
		return nil
	}
}

func (b *Bridge) awaitGrant(ctx context.Context, operation *controlOperation) (UseGrant, error) {
	if err := operation.wait(ctx); err != nil {
		return UseGrant{}, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return operation.grantResult()
}

func (r controlReceipt) operation(id string, key *realmSigner) (*controlOperation, error) {
	result, err := r.result(id, key)
	if err != nil {
		return nil, err
	}
	o := &controlOperation{id: id, controlRequestIdentity: r.controlRequestIdentity, result: result, done: make(chan struct{})}
	close(o.done)
	return o, nil
}

// Each identity keeps one slot while reading, running or retrying its receipt.
type operationSlot struct {
	original *controlOperation
	lookup   *receiptLookup
}

type receiptLookup struct {
	done      chan struct{}
	operation *controlOperation
	err       error
}

// Reserve receipt lookups alongside live operations before entering the single
// SQLite connection. Concurrent observations of the same identity share a read.
func (b *Bridge) operationLocked(ctx context.Context, id string) (*controlOperation, error) {
	if !frame.ValidName(id) {
		return nil, frame.ErrInvalid
	}
	for {
		slot := b.operations[id]
		if slot == nil {
			if len(b.operations) >= b.config.MaxPending {
				return nil, frame.ErrCapacity
			}
			slot = new(operationSlot)
			b.operations[id] = slot
		}
		if pending := slot.lookup; pending != nil {
			b.mu.Unlock()
			select {
			case <-ctx.Done():
				b.mu.Lock()
				return nil, frame.ContextError(ctx)
			case <-pending.done:
			}
			b.mu.Lock()
			if pending.operation != nil || pending.err != nil {
				return pending.operation, pending.err
			}
			continue
		}
		original := slot.original
		if original != nil {
			select {
			case <-original.done:
			default:
				return original, nil
			}
		}
		pending := &receiptLookup{done: make(chan struct{})}
		slot.lookup = pending
		b.mu.Unlock()
		if original != nil {
			switch err := original.archive(ctx); {
			case errors.Is(err, sql.ErrNoRows):
			case err != nil:
				pending.err = errors.Join(sqlite.ErrIndeterminate, err)
			default:
				pending.operation = original
			}
		} else {
			pending.operation, pending.err = b.readReceipt(ctx, id)
		}
		b.mu.Lock()
		slot.lookup = nil
		if original == nil || pending.err == nil {
			delete(b.operations, id)
		}
		close(pending.done)
		return pending.operation, pending.err
	}
}

func (b *Bridge) readReceipt(ctx context.Context, id string) (*controlOperation, error) {
	raw, err := b.config.Store.RealmReceipt(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var receipt controlReceipt
	if err = value.DecodeValue(raw, &receipt, "control receipt"); err != nil {
		return nil, errors.Join(sqlite.ErrConflict, err)
	}
	return receipt.operation(id, &b.signer)
}

func (o *controlOperation) archive(ctx context.Context) error {
	if o.receiptReservation == nil {
		return nil
	}
	data, err := marshalControl(o.receipt())
	if err != nil {
		return err
	}
	return o.receiptReservation.Record(ctx, data)
}

func (b *Bridge) reserveReceipt(ctx context.Context, operation *controlOperation) error {
	receipt := operation.receipt()
	identity, err := requestDigest(receipt.controlRequestIdentity)
	if err != nil {
		return err
	}
	for _, failure := range receiptFailures {
		receipt.Failures = append(receipt.Failures, failure.code)
	}
	maximum, err := encodedSize(receipt)
	if err != nil {
		return err
	}
	switch operation.Kind {
	case publishOperation, acquireOperation, acquirePlanOperation:
		if maximum > math.MaxInt64-b.config.MaxMessageBytes {
			return frame.ErrCapacity
		}
		maximum += b.config.MaxMessageBytes
	}
	operation.receiptReservation, err = b.config.Store.ReserveRealmReceipt(ctx, operation.id, identity, maximum)
	return err
}

package sqlite

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	modernc "modernc.org/sqlite"
)

type acquisitionBoundary string

const (
	beginAcquisition  acquisitionBoundary = "begin"
	policyAcquisition acquisitionBoundary = "read-policy"
)

func (b acquisitionBoundary) loseAcknowledgement(injected *atomic.Bool) transactionFault {
	if b == beginAcquisition {
		return transactionFault{afterExec: func(query string) error {
			if query == "BEGIN IMMEDIATE" && injected.CompareAndSwap(false, true) {
				return context.Canceled
			}
			return nil
		}}
	}
	return transactionFault{afterAuthorize: func(authorizer modernc.AuthorizerFn) error {
		if authorizer != nil && authorizer(modernc.AuthInsert, "", "", "", "") == modernc.AuthorizerDeny && injected.CompareAndSwap(false, true) {
			return context.Canceled
		}
		return nil
	}}
}

func TestAcquisitionAcknowledgementLossSettlesOriginalConnection(t *testing.T) {
	for _, boundary := range []acquisitionBoundary{beginAcquisition, policyAcquisition} {
		t.Run(string(boundary), func(t *testing.T) {
			store, owner, admission := testStore(t)
			var injected atomic.Bool
			installTransactionFault(t, store, boundary.loseAcknowledgement(&injected))
			var err error
			if boundary == beginAcquisition {
				_, err = owner.Prepare(t.Context(), []byte("interrupted acquisition"))
			} else {
				err = store.Read(t.Context(), func(Reader) error {
					t.Fatal("unacknowledged read scope entered its callback")
					return nil
				})
			}
			if !injected.Load() || !errors.Is(err, context.Canceled) {
				t.Fatalf("acquisition boundary not reached: injected=%t error=%v", injected.Load(), err)
			}
			id, err := owner.Prepare(t.Context(), []byte("next acquisition"))
			if err != nil || id.Sequence != 1 || admission.RecoveryError() != nil {
				t.Fatalf("connection returned before its state was restored: id=%+v error=%v recovery=%v", id, err, admission.RecoveryError())
			}
		})
	}
}

package remoteauthor

import (
	"context"
	"crypto/tls"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Tangerg/frame/process/remote"
	"github.com/Tangerg/frame/sdk/go"
)

func TestInspectionReconnectsOnlyBeforeAdmission(t *testing.T) {
	authenticationFailure := &tls.CertificateVerificationError{Err: errors.New("untrusted certificate")}
	for _, test := range []struct {
		name         string
		admitted     bool
		initial      error
		retried      error
		cancel       bool
		want         error
		wantAttempts int
		wantWait     time.Duration
	}{
		{name: "fresh admission", initial: remote.ErrEndpointUnavailable, wantAttempts: 2, wantWait: reconnectDelay},
		{name: "bounded", initial: remote.ErrEndpointUnavailable, retried: remote.ErrEndpointUnavailable, want: remote.ErrEndpointUnavailable, wantAttempts: 2, wantWait: reconnectDelay},
		{name: "successor refused", initial: remote.ErrEndpointUnavailable, retried: authenticationFailure, want: authenticationFailure, wantAttempts: 2, wantWait: reconnectDelay},
		{name: "certificate rejected", initial: authenticationFailure, want: authenticationFailure, wantAttempts: 1},
		{name: "target mismatch", initial: frame.ErrContractMismatch, want: frame.ErrContractMismatch, wantAttempts: 1},
		{name: "admitted", admitted: true, initial: remote.ErrEndpointUnavailable, want: remote.ErrEndpointUnavailable, wantAttempts: 1},
		{name: "canceled", initial: remote.ErrEndpointUnavailable, cancel: true, want: context.Canceled, wantAttempts: 1, wantWait: reconnectDelay / 2},
	} {
		t.Run(test.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				if test.cancel {
					timer := time.AfterFunc(test.wantWait, cancel)
					defer timer.Stop()
				}
				start := time.Now()
				attempts := 0
				err := inspectWithReconnect(ctx, func() (bool, error) {
					attempts++
					if attempts == 1 {
						return test.admitted, test.initial
					}
					return test.retried == nil, test.retried
				})
				if err != test.want || attempts != test.wantAttempts || time.Since(start) != test.wantWait {
					t.Fatalf("inspection = %v after %d attempts and %v", err, attempts, time.Since(start))
				}
			})
		})
	}
}

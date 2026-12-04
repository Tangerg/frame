package host_test

import (
	"context"
	"errors"
	"testing"

	"github.com/Tangerg/frame/internal/testcheck"
	framehost "github.com/Tangerg/frame/sdk/go/host"
	"github.com/Tangerg/frame/sdk/go/value"
)

func TestInterruptedAdmissionReadAndRecoveryRequireRecovery(t *testing.T) {
	cause := errors.New("original admission callback interrupted")
	for _, boundary := range []struct {
		name    string
		restore bool
	}{
		{name: "retained dependency read"},
		{name: "restoration", restore: true},
	} {
		t.Run(boundary.name, func(t *testing.T) {
			ctx := testContext(t)
			admission := framehost.NewAdmission()
			repaired := false
			owner := framehost.UseOwner{ID: "consumer.documents", Held: func(context.Context, framehost.InstallationID) ([]value.Digest, error) {
				if !repaired {
					panic(cause)
				}
				return nil, nil
			}}
			testcheck.NoError(t, admission.RegisterUseOwner(owner))
			read := func(ctx context.Context) error {
				return admission.CheckUnused(ctx, "original")
			}
			apply := func() error { return admission.Admit(ctx, read) }
			if boundary.restore {
				apply = func() error {
					return admission.Recover(ctx, func(context.Context) error { panic(cause) })
				}
			}
			finished := make(chan any, 1)
			go func() {
				defer func() { finished <- recover() }()
				_ = apply()
				t.Error("interrupted callback returned normally")
			}()
			select {
			case recovered := <-finished:
				if recovered != cause {
					t.Fatalf("original interruption changed: %v", recovered)
				}
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			if err := admission.RecoveryError(); !errors.Is(err, framehost.ErrRecoveryRequired) {
				t.Errorf("interrupted %s left admission open: %v", boundary.name, err)
			}
			called := false
			if err := admission.Admit(ctx, func(context.Context) error { called = true; return nil }); called || !errors.Is(err, framehost.ErrRecoveryRequired) {
				t.Errorf("new work escaped the interrupted owner: called=%t, error=%v", called, err)
			}
			repaired = true
			if err := admission.Recover(ctx, read); err != nil {
				t.Fatalf("original owner could not recover: %v", err)
			}
			if err := admission.Admit(ctx, func(context.Context) error { return nil }); err != nil {
				t.Fatalf("completed recovery did not reopen admission: %v", err)
			}
		})
	}
}

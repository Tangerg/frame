package host_test

import (
	"context"
	"errors"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"weak"

	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/sdk/go"
	framehost "github.com/Tangerg/frame/sdk/go/host"
)

func TestUseApprovalConclusionOwnsSettlement(t *testing.T) {
	diagnostic := errors.New("original approval diagnostic")
	for _, scenario := range []struct {
		name       string
		state      framehost.CommitState
		err        error
		published  bool
		settles    int64
		recovery   bool
		acquireErr error
	}{
		{name: "refused", state: framehost.NotCommitted, err: frame.ErrCapacity, acquireErr: frame.ErrCapacity},
		{name: "refused without diagnostic", state: framehost.NotCommitted, acquireErr: framehost.ErrUnavailable},
		{name: "committed", state: framehost.Committed, published: true, settles: 1},
		{name: "committed with diagnostic", state: framehost.Committed, err: diagnostic, acquireErr: diagnostic, settles: 1},
		{name: "indeterminate", state: framehost.CommitIndeterminate, err: diagnostic, acquireErr: diagnostic, settles: 1, recovery: true},
		{name: "indeterminate without diagnostic", state: framehost.CommitIndeterminate, acquireErr: framehost.ErrRecoveryRequired, settles: 1, recovery: true},
		{name: "invalid conclusion", acquireErr: framehost.ErrRecoveryRequired, settles: 1, recovery: true},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			protection := &reservedUseProtection{
				releases: make(chan recordedUseRelease, 1),
				approve:  func() (framehost.CommitState, error) { return scenario.state, scenario.err },
			}
			host := testHost(t, framehost.Config{Authority: protectionAuthority(protection), Limits: framehost.Limits{MaxUses: 1}})
			root, cleanups := installCleanupProbe(t, host, "provider", "original provider")
			owner, scope := ownerAndScope(t, host)
			use, err := host.AcquireUnit(testContext(t), "realm", root, framehost.UseConfig{Owner: owner, Scope: scope, ExecutionID: "original-execution"})
			if use.Valid() != scenario.published || !errors.Is(err, scenario.acquireErr) {
				t.Fatalf("approval conclusion: published=%v, error=%v", use.Valid(), err)
			}
			if outcome, err := owner.Close(testContext(t)); !outcome.Released || err != nil {
				t.Fatalf("original owner did not retire: %+v, %v", outcome, err)
			}
			if calls := protection.releaseCalls.Load(); calls != scenario.settles {
				t.Fatalf("settlements=%d, want %d", calls, scenario.settles)
			}
			if scenario.settles != 0 {
				release := <-protection.releases
				if release.approval.ID != protection.approval.ID || release.proof.CloseID == 0 {
					t.Errorf("settlement lost its original identity or proof: %+v", release)
				}
			}
			if recovery := host.Admission().RecoveryError(); errors.Is(recovery, framehost.ErrRecoveryRequired) != scenario.recovery {
				t.Fatalf("recovery=%v, want fenced=%v", recovery, scenario.recovery)
			}
			if protection.approvals.Load() != 1 || cleanups.Load() != 0 {
				t.Fatalf("approval repeated or shared instance retired: approvals=%d, cleanups=%d", protection.approvals.Load(), cleanups.Load())
			}
			if !scenario.recovery {
				localOwner, scope := ownerAndScope(t, host)
				local, err := host.AcquireUnit(testContext(t), "", root, framehost.UseConfig{Owner: localOwner, Scope: scope})
				if err != nil {
					t.Fatalf("concluded approval blocked subsequent admission: %v", err)
				}
				if outcome, err := local.Close(testContext(t)); !outcome.Released || err != nil {
					t.Fatalf("subsequent borrow did not retire: %+v, %v", outcome, err)
				}
			}
			if outcome, err := host.Close(testContext(t)); !outcome.Released || err != nil {
				t.Fatalf("original provider did not retire: %+v, %v", outcome, err)
			}
			if cleanups.Load() != 1 {
				t.Errorf("original instance cleanup ran %d times", cleanups.Load())
			}
		})
	}
}

func TestInterruptedUseApprovalKeepsOriginalSettlement(t *testing.T) {
	for _, interruption := range []string{"error", "panic"} {
		t.Run(interruption, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				approvalFailure := errors.New("original approval acknowledgement lost")
				settlementFailure := errors.New("original approval settlement unavailable")
				protection := &reservedUseProtection{
					failures: 2,
					failure:  settlementFailure,
					releases: make(chan recordedUseRelease, 3),
					approve: func() (framehost.CommitState, error) {
						if interruption == "panic" {
							panic(approvalFailure)
						}
						return framehost.CommitIndeterminate, approvalFailure
					},
				}
				host, err := framehost.New(t.Context(), framehost.Config{Authority: protectionAuthority(protection)})
				testcheck.NoError(t, err)
				root, cleanups := installCleanupProbe(t, host, "provider", "original provider")
				owner, scope := ownerAndScope(t, host)
				completed := make(chan struct{})
				go func() {
					defer close(completed)
					defer func() {
						recovered := recover()
						if interruption == "panic" && recovered != approvalFailure {
							t.Errorf("approval panic changed: %v", recovered)
						}
					}()
					use, err := host.AcquireUnit(t.Context(), "realm", root, framehost.UseConfig{Owner: owner, Scope: scope, ExecutionID: "original-execution"})
					if interruption != "error" || use.Valid() || !errors.Is(err, approvalFailure) {
						t.Errorf("interrupted approval conclusion: use=%v, error=%v", use, err)
					}
				}()
				<-completed
				synctest.Wait()
				if protection.releaseCalls.Load() != 1 || cleanups.Load() != 0 {
					t.Fatalf("unknown approval released its original owner: settlements=%d, cleanups=%d", protection.releaseCalls.Load(), cleanups.Load())
				}
				testcheck.ErrorIs(t, host.Admission().RecoveryError(), framehost.ErrRecoveryRequired, "interrupted approval left admission open")
				outcome, err := host.Close(testContext(t))
				if outcome.Released || !errors.Is(err, settlementFailure) || cleanups.Load() != 0 || protection.releaseCalls.Load() != 2 {
					t.Fatalf("failed original settlement freed its provider: %+v, %v", outcome, err)
				}
				outcome, err = host.Close(testContext(t))
				if !outcome.Released || err != nil && !errors.Is(err, frame.ErrCloseFailed) || cleanups.Load() != 1 || protection.releaseCalls.Load() != 3 {
					t.Fatalf("explicit retry did not settle original approval: %+v, %v", outcome, err)
				}
				var original frame.ReleaseProof
				for range 3 {
					release := <-protection.releases
					if original.CloseID == 0 {
						original = release.proof
					}
					if release.approval.ID != protection.approval.ID || release.proof != original || original.CloseID == 0 {
						t.Errorf("settlement replaced original identity or proof: %+v", release)
					}
				}
				if protection.approvals.Load() != 1 {
					t.Errorf("settlement retried approval: %d", protection.approvals.Load())
				}
				if outcome, err := owner.Close(testContext(t)); !outcome.Released || err != nil && !errors.Is(err, frame.ErrCloseFailed) {
					t.Errorf("original owner remained pending: %+v, %v", outcome, err)
				}
			})
		})
	}
}

type interruptedUseRelease struct {
	release func() error
	calls   atomic.Int64
}

func (*interruptedUseRelease) ApproveUse(context.Context, framehost.UseApproval) (framehost.CommitState, error) {
	return framehost.Committed, nil
}

func (p *interruptedUseRelease) SettleUse(context.Context, framehost.UseApproval, frame.ReleaseProof) error {
	if p.calls.Add(1) == 1 {
		return p.release()
	}
	return nil
}

func TestUseReleasePanicPreservesUnsettledProtection(t *testing.T) {
	cause := errors.New("original release failure")
	protection := &interruptedUseRelease{release: func() error { panic(cause) }}
	host, owner, use := acquireProtectedUse(t, protection)
	outcome, err := use.Close(testContext(t))
	if outcome.Released || !errors.Is(err, cause) {
		t.Fatalf("interrupted release lost its settlement conclusion or cause: %+v, %v", outcome, err)
	}
	testcheck.ErrorIs(t, host.Admission().RecoveryError(), framehost.ErrRecoveryRequired, "interrupted durable release left admission open")
	if protection.calls.Load() != 1 {
		t.Fatalf("release retried without a caller: %d", protection.calls.Load())
	}
	if outcome, err = use.Close(testContext(t)); err != nil || !outcome.Released || protection.calls.Load() != 2 {
		t.Fatalf("explicit close did not settle the original release: %+v, %v, calls=%d", outcome, err, protection.calls.Load())
	}
	_, err = owner.Close(testContext(t))
	testcheck.NoError(t, err)
	_, err = host.Close(testContext(t))
	testcheck.NoError(t, err)
}

func acquireProtectedUse(t *testing.T, protection framehost.ExecutionProtection) (framehost.Host, frame.Lifetime, framehost.Use) {
	t.Helper()
	host, err := framehost.New(context.Background(), framehost.Config{Authority: protectionAuthority(protection)})
	testcheck.NoError(t, err)
	owner := frame.NewLifetime(context.Background())
	grant, err := host.Admission().OpenScope(testContext(t), "consumer")
	testcheck.NoError(t, err)
	plugin := installNative(t, host, "provider", framehost.Unit{
		Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo},
		Setup:       func(context.Context, framehost.Setup) ([]framehost.ExportValue, error) { return nil, nil },
	})
	use, err := host.AcquireUnit(testContext(t), "realm", framehost.UnitRef{InstallationID: "provider", Release: plugin.Revision(), UnitID: "main"}, framehost.UseConfig{Owner: owner, Scope: grant, ExecutionID: "original-execution"})
	testcheck.NoError(t, err)
	return host, owner, use
}

type gatedUseRelease struct {
	entered chan struct{}
	result  chan error
	calls   atomic.Int64
}

func TestUseSettlementRetryPreservesOriginalFailureIdentities(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		protection := &gatedUseRelease{entered: make(chan struct{}), result: make(chan error)}
		host, owner, use := acquireProtectedUse(t, protection)
		original := errors.New("original resource failure")
		settlement := errors.New("original settlement failure")
		if _, err := use.Lifetime().Own(frame.Resource{Name: "original execution", Close: func(context.Context) (frame.ReleaseState, error) {
			return frame.ResourceReleased, original
		}}); err != nil {
			t.Fatal(err)
		}
		causes := owner.ObserveCloseCauses()
		closing := owner.BeginClose(frame.ErrClosed)
		<-protection.entered
		protection.result <- settlement
		first, err := closing.Wait(t.Context())
		if first.Released || !errors.Is(err, frame.ErrUnconfirmedRelease) || !errors.Is(causes.Err(), original) || !errors.Is(causes.Err(), settlement) {
			t.Errorf("failed settlement lost original exit or failure facts: outcome=%+v error=%v causes=%v", first, err, causes.Err())
		}
		type closeResult struct {
			outcome frame.CloseOutcome
			err     error
		}
		closed := make(chan closeResult, 1)
		go func() { outcome, err := use.Close(t.Context()); closed <- closeResult{outcome, err} }()
		<-protection.entered
		protection.result <- nil
		result := <-closed
		if !result.outcome.Released || !errors.Is(result.err, original) {
			t.Errorf("retry replaced original resource failure: outcome=%+v error=%v", result.outcome, result.err)
		}
		last, err := closing.WaitReleased(t.Context())
		if !last.Released || last.ID != first.ID || !errors.Is(err, frame.ErrCloseFailed) {
			t.Errorf("retry replaced original parent close: outcome=%+v error=%v", last, err)
		}
		for _, cause := range []error{original, settlement} {
			if !errors.Is(causes.Err(), cause) || strings.Count(causes.Err().Error(), cause.Error()) != 1 {
				t.Errorf("parent lost or duplicated an original failure after retry: cause=%v report=%v", cause, causes.Err())
			}
		}
		if outcome, err := host.Close(t.Context()); !outcome.Released || !errors.Is(err, frame.ErrCloseFailed) {
			t.Errorf("Host lost its bounded close conclusion: outcome=%+v error=%v", outcome, err)
		}
	})
}

func retiredUseFailurePayload(t *testing.T) (framehost.Use, weak.Pointer[retainedPayload]) {
	t.Helper()
	protection := &interruptedUseRelease{release: func() error { return errors.New("settlement unavailable") }}
	host, owner, use := acquireProtectedUse(t, protection)
	payload := new(retainedPayload)
	original := &cleanupCause{payload: payload}
	if _, err := use.Lifetime().Own(frame.Resource{Name: "original failure payload", Close: func(context.Context) (frame.ReleaseState, error) {
		return frame.ResourceReleased, original
	}}); err != nil {
		t.Fatal(err)
	}
	if outcome, err := use.Close(testContext(t)); outcome.Released || !errors.Is(err, original) {
		t.Fatalf("failed settlement lost its original failure: outcome=%+v error=%v", outcome, err)
	}
	if outcome, err := use.Close(testContext(t)); !outcome.Released || !errors.Is(err, original) {
		t.Fatalf("retry lost its original failure: outcome=%+v error=%v", outcome, err)
	}
	if outcome, err := owner.Close(testContext(t)); !outcome.Released || !errors.Is(err, frame.ErrCloseFailed) {
		t.Fatalf("owner lost its bounded conclusion: outcome=%+v error=%v", outcome, err)
	}
	if outcome, err := host.Close(testContext(t)); !outcome.Released || !errors.Is(err, frame.ErrCloseFailed) {
		t.Fatalf("Host lost its bounded conclusion: outcome=%+v error=%v", outcome, err)
	}
	return use, weak.Make(payload)
}

func TestRetiredUseDropsOriginalFailureObservation(t *testing.T) {
	use, payload := retiredUseFailurePayload(t)
	awaitCollected(t, payload)
	if outcome, err := use.Close(testContext(t)); !outcome.Released || !errors.Is(err, frame.ErrCloseFailed) {
		t.Fatalf("terminal Use lost its bounded conclusion: outcome=%+v error=%v", outcome, err)
	}
	runtime.KeepAlive(use)
}

func (*gatedUseRelease) ApproveUse(context.Context, framehost.UseApproval) (framehost.CommitState, error) {
	return framehost.Committed, nil
}

func (p *gatedUseRelease) SettleUse(context.Context, framehost.UseApproval, frame.ReleaseProof) error {
	p.calls.Add(1)
	p.entered <- struct{}{}
	return <-p.result
}

func TestOverlappingUseClosesCannotPreauthorizeAnotherFailureRetry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		protection := &gatedUseRelease{entered: make(chan struct{}), result: make(chan error)}
		host, owner, use := acquireProtectedUse(t, protection)
		first, second := errors.New("first release failure"), errors.New("second release failure")
		use.Lifetime().BeginClose(frame.ErrClosed)
		<-protection.entered
		protection.result <- first
		synctest.Wait()

		type closeResult struct {
			outcome frame.CloseOutcome
			err     error
		}
		closed := make(chan closeResult, 2)
		closeUse := func() {
			outcome, err := use.Close(t.Context())
			closed <- closeResult{outcome, err}
		}
		go closeUse()
		<-protection.entered
		go closeUse()
		synctest.Wait()
		protection.result <- second
		synctest.Wait()
		if calls := protection.calls.Load(); calls != 2 {
			t.Errorf("overlapping closes authorized an unobserved failure's retry: calls=%d", calls)
		}
		for range 2 {
			result := <-closed
			if result.outcome.Released || !errors.Is(result.err, second) {
				t.Errorf("overlapping close lost the original failed attempt: %+v, %v", result.outcome, result.err)
			}
		}

		go closeUse()
		<-protection.entered
		protection.result <- nil
		result := <-closed
		if !result.outcome.Released || result.err != nil || protection.calls.Load() != 3 {
			t.Errorf("later explicit close did not settle the original release: %+v, %v, calls=%d", result.outcome, result.err, protection.calls.Load())
		}
		if _, err := owner.Close(t.Context()); err != nil {
			t.Error(err)
		}
		if _, err := host.Close(t.Context()); err != nil {
			t.Error(err)
		}
	})
}

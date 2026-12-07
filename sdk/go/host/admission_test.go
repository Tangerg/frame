package host_test

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"weak"

	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/sdk/go"
	framehost "github.com/Tangerg/frame/sdk/go/host"
	"github.com/Tangerg/frame/sdk/go/sqlite"
	"github.com/Tangerg/frame/sdk/go/value"
)

func ownerHolding(id string, releases ...value.Digest) framehost.UseOwner {
	return framehost.UseOwner{ID: id, Held: func(context.Context, framehost.InstallationID) ([]value.Digest, error) {
		return releases, nil
	}}
}

func TestRecoveryOwnsOnlyItsMaintenanceInterval(t *testing.T) {
	admission := framehost.NewAdmission()
	if err := admission.Recover(t.Context(), nil); !errors.Is(err, frame.ErrInvalid) || admission.RecoveryError() != nil {
		t.Fatalf("missing restoration changed admission: %v, %v", err, admission.RecoveryError())
	}
	admission.RequireRecovery(errors.New("original operation needs confirmation"))
	var observed context.Context
	err := admission.Recover(t.Context(), func(ctx context.Context) error {
		observed = ctx
		testcheck.ErrorIs(t, admission.CheckAdmitted(ctx), frame.ErrInvalid, "restoration authorized a new mutation")
		return admission.CheckMaintenance(ctx)
	})
	testcheck.NoError(t, err)
	testcheck.ErrorIs(t, admission.CheckMaintenance(observed), frame.ErrInvalid, "restoration proof survived its interval")
}

func TestUnavailableUseOwnerFencesAdmissionUntilRecovered(t *testing.T) {
	ctx := testContext(t)
	host := testHost(t, framehost.Config{})
	plugin := installNative(t, host, "retained", framehost.Unit{Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo}, Setup: func(context.Context, framehost.Setup) ([]framehost.ExportValue, error) {
		return nil, nil
	}})
	unavailable := errors.New("original business store is unavailable")
	owner := framehost.UseOwner{ID: "consumer.documents", Held: func(context.Context, framehost.InstallationID) ([]value.Digest, error) {
		return nil, unavailable
	}}
	testcheck.NoError(t, host.Admission().RegisterUseOwner(owner))
	if err := host.Uninstall(ctx, "retained"); !errors.Is(err, unavailable) || !errors.Is(err, framehost.ErrRecoveryRequired) {
		t.Fatalf("unknown business retention was treated as unused: %v", err)
	}
	if err := host.Admission().RecoveryError(); !errors.Is(err, unavailable) || !errors.Is(err, framehost.ErrRecoveryRequired) {
		t.Fatalf("owner failure did not retain a recovery barrier: %v", err)
	}
	_, err := host.Install(ctx, framehost.InstallationConfig{ID: "after-failure", Plugin: plugin, Enabled: true})
	testcheck.ErrorIs(t, err, framehost.ErrRecoveryRequired, "new admission escaped the required owner")
	restore := func(ctx context.Context) error {
		_, err := host.Admission().Retained(ctx, "retained")
		return err
	}
	testcheck.ErrorIs(t, host.Admission().Recover(ctx, restore), unavailable, "failed restoration cleared the owner failure")
	unavailable = nil
	if err := host.Admission().Recover(ctx, restore); err != nil {
		t.Fatalf("repaired owner could not recover: %v", err)
	}
	if err := host.Admission().RecoveryError(); err != nil {
		t.Fatalf("completed owner restoration retained a stale barrier: %v", err)
	}
	testcheck.NoError(t, host.Uninstall(ctx, "retained"))
	_, err = host.Install(ctx, framehost.InstallationConfig{ID: "after-recovery", Plugin: plugin, Enabled: true})
	testcheck.NoError(t, err)
}

func TestInvalidUseOwnerReleaseRequiresRecovery(t *testing.T) {
	admission := framehost.NewAdmission()
	owner := framehost.UseOwner{ID: "consumer.documents", Held: func(context.Context, framehost.InstallationID) ([]value.Digest, error) {
		return []value.Digest{{}}, nil
	}}
	testcheck.NoError(t, admission.RegisterUseOwner(owner))
	if err := admission.CheckUnused(t.Context(), "original"); !errors.Is(err, frame.ErrInvalid) || !errors.Is(err, framehost.ErrRecoveryRequired) {
		t.Fatalf("invalid required owner release was accepted: %v", err)
	}
	testcheck.ErrorIs(t, admission.RecoveryError(), framehost.ErrRecoveryRequired, "invalid owner did not fence admission")
}

func TestUseOwnerCancellationDoesNotHideConcurrentFailure(t *testing.T) {
	for _, test := range []struct {
		name        string
		storageFail bool
	}{
		{"request cancellation", false},
		{"cancellation and storage failure", true},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx, cancel := context.WithCancelCause(t.Context())
			defer cancel(nil)
			requestCause := errors.New("caller ended its wait")
			storageFailure := errors.New("business store read failed")
			admission := framehost.NewAdmission()
			owner := framehost.UseOwner{ID: "consumer.documents", Held: func(context.Context, framehost.InstallationID) ([]value.Digest, error) {
				cancel(requestCause)
				failure := errors.Join(ctx.Err(), context.Cause(ctx))
				if test.storageFail {
					failure = errors.Join(failure, storageFailure)
				}
				return nil, fmt.Errorf("read original rows: %w", failure)
			}}
			testcheck.NoError(t, admission.RegisterUseOwner(owner))
			err := admission.CheckUnused(ctx, "original")
			if !errors.Is(err, context.Canceled) || !errors.Is(err, requestCause) {
				t.Fatalf("request cancellation was lost: %v", err)
			}
			if test.storageFail {
				if !errors.Is(err, storageFailure) || !errors.Is(admission.RecoveryError(), framehost.ErrRecoveryRequired) {
					t.Fatalf("cancellation hid the owner failure: %v; recovery: %v", err, admission.RecoveryError())
				}
			} else if err := admission.RecoveryError(); err != nil {
				t.Fatalf("caller cancellation poisoned the owner: %v", err)
			}
		})
	}
}

func TestDestructiveReadSealsItsBusinessOwnerSet(t *testing.T) {
	a := framehost.NewAdmission()
	entered, resume := make(chan struct{}), make(chan struct{})
	original := framehost.UseOwner{ID: "consumer.documents", Held: func(context.Context, framehost.InstallationID) ([]value.Digest, error) {
		close(entered)
		<-resume
		return nil, nil
	}}
	testcheck.NoError(t, a.RegisterUseOwner(original))
	finished := make(chan error, 1)
	go func() {
		finished <- a.Admit(t.Context(), func(context.Context) error { return a.CheckUnused(t.Context(), "install") })
	}()
	<-entered
	late := ownerHolding("late", value.Hash(nil))
	err := a.RegisterUseOwner(late)
	close(resume)
	testcheck.ErrorIs(t, err, frame.ErrClosed, "late business owner entered destructive decision")
	testcheck.NoError(t, <-finished)
}

func TestAdmissionProofRequiresAnActiveUncancelledContext(t *testing.T) {
	admission := framehost.NewAdmission()
	for _, test := range []struct {
		name string
		ctx  context.Context
	}{
		{name: "unadmitted context", ctx: context.Background()},
	} {
		t.Run(test.name, func(t *testing.T) {
			testcheck.ErrorIs(t, admission.CheckAdmitted(test.ctx), frame.ErrInvalid, "invalid admission context")
		})
	}
	var retained context.Context
	cause := errors.New("original admitted request cancelled")
	testcheck.NoError(t, admission.Admit(t.Context(), func(admitted context.Context) error {
		retained = admitted
		testcheck.NoError(t, admission.CheckAdmitted(admitted))
		cancelled, cancel := context.WithCancelCause(admitted)
		cancel(cause)
		if err := admission.CheckAdmitted(cancelled); !errors.Is(err, context.Canceled) || !errors.Is(err, cause) {
			t.Errorf("cancelled capability still authorized work: %v", err)
		}
		return nil
	}))
	testcheck.ErrorIs(t, admission.CheckAdmitted(retained), frame.ErrInvalid, "retained admission capability")
}

type recoveryBudgetCause struct {
	detail  string
	onError func()
	_       [4096]byte
}

func (e *recoveryBudgetCause) Error() string {
	if e.onError != nil {
		e.onError()
	}
	return e.detail
}

func reportAdditionalRecovery(admission framehost.Admission) []weak.Pointer[recoveryBudgetCause] {
	var reports []weak.Pointer[recoveryBudgetCause]
	for range 64 {
		cause := &recoveryBudgetCause{detail: "later report does not own unresolved resources"}
		admission.RequireRecovery(cause)
		reports = append(reports, weak.Make(cause))
	}
	return reports
}

func TestRecoveryDiagnosticsRetainTheFirstCauseWithoutAccumulatingErrorGraphs(t *testing.T) {
	admission := framehost.NewAdmission()
	dependency := framehost.ReleaseRef{InstallationID: "original", Release: value.Hash([]byte("original-release"))}
	testcheck.NoError(t, admission.RegisterUseOwner(ownerHolding("consumer.original", dependency.Release)))
	first := &recoveryBudgetCause{detail: strings.Repeat("original failure ", 1000)}
	first.onError = func() { admission.Scope("diagnostic") }
	admission.RequireRecovery(first)
	before := admission.RecoveryError()
	reports := reportAdditionalRecovery(admission)
	for _, report := range reports {
		awaitCollected(t, report)
	}
	observed := admission.RecoveryError()
	if !errors.Is(observed, framehost.ErrRecoveryRequired) || !errors.Is(observed, first) {
		t.Fatalf("bounded diagnostics lost the original recovery cause: %v", observed)
	}
	if original, ok := errors.AsType[*recoveryBudgetCause](observed); !ok || original != first {
		t.Fatal("bounded diagnostics changed the original typed cause")
	}
	if detail := observed.Error(); len(detail) > 2304 || !strings.Contains(detail, "64 additional recovery reports") {
		t.Fatalf("diagnostic projection is unbounded or lost its count: bytes=%d", len(detail))
	}
	if strings.Contains(before.Error(), "additional recovery reports") {
		t.Fatal("later reports mutated an earlier diagnostic snapshot")
	}
	testcheck.ErrorIs(t, admission.CheckUnused(t.Context(), "original"), framehost.ErrInUse, "diagnostic compaction erased an original business dependency")
	testcheck.NoError(t, admission.Recover(t.Context(), func(context.Context) error { return nil }))
	if err := admission.RecoveryError(); err != nil {
		t.Fatalf("successful recovery retained old diagnostics: %v", err)
	}
	next := errors.New("next original failure")
	admission.RequireRecovery(next)
	if err := admission.RecoveryError(); !errors.Is(err, next) || errors.Is(err, first) || strings.Contains(err.Error(), "additional recovery reports") {
		t.Fatalf("new recovery fence inherited the preceding diagnostics: %v", err)
	}
	runtime.KeepAlive(admission)
}

func TestRepeatedRecoveryCauseInvalidatesInFlightRecovery(t *testing.T) {
	admission := framehost.NewAdmission()
	cause := errors.New("original operation remains unsettled")
	admission.RequireRecovery(cause)
	err := admission.Recover(t.Context(), func(context.Context) error {
		admission.RequireRecovery(cause)
		return nil
	})
	if !errors.Is(err, framehost.ErrRecoveryRequired) || !errors.Is(err, cause) {
		t.Fatalf("an equal cause reused the old recovery authority: %v", err)
	}
	testcheck.ErrorIs(t, admission.RecoveryError(), cause, "in-flight recovery erased the latest report")
}

func TestAdditionalRecoveryReportPreventsAnOlderRecoveryFromClearingTheFence(t *testing.T) {
	ctx := testContext(t)
	admission := framehost.NewAdmission()
	first := errors.New("original unsettled operation")
	admission.RequireRecovery(first)
	entered, release := make(chan struct{}), make(chan struct{})
	finished := make(chan error, 1)
	go func() {
		finished <- admission.Recover(ctx, func(context.Context) error {
			close(entered)
			<-release
			return nil
		})
	}()
	select {
	case <-entered:
	case <-ctx.Done():
		close(release)
		t.Fatal(ctx.Err())
	}
	admission.RequireRecovery(errors.New("another original owner requires settlement"))
	close(release)
	if err := <-finished; !errors.Is(err, framehost.ErrRecoveryRequired) || !errors.Is(err, first) {
		t.Fatalf("late recovery cleared a newly reported failure: %v", err)
	}
	called := false
	if err := admission.Admit(ctx, func(context.Context) error { called = true; return nil }); !errors.Is(err, framehost.ErrRecoveryRequired) || called {
		t.Fatalf("new admission crossed the retained fence: called=%v, %v", called, err)
	}
	if err := admission.Recover(ctx, func(context.Context) error { return nil }); err != nil || admission.RecoveryError() != nil {
		t.Fatalf("fresh original-owner recovery could not clear its own fence: %v", err)
	}
	if err := admission.Admit(ctx, func(context.Context) error { called = true; return nil }); err != nil || !called {
		t.Fatalf("confirmed recovery left admission closed: called=%v, %v", called, err)
	}
}

func TestScopeCapacityRetainsFencedGenerations(t *testing.T) {
	admission, err := framehost.NewAdmissionWithLimits(framehost.AdmissionLimits{MaxScopes: 1})
	testcheck.NoError(t, err)
	admission.FenceScope("never-opened")
	if _, exists := admission.Scope("never-opened"); exists {
		t.Fatal("fencing a scope with no authority allocated a tombstone")
	}
	original, err := admission.OpenScope(t.Context(), "original")
	testcheck.NoError(t, err)
	_, err = admission.OpenScope(t.Context(), "another")
	testcheck.ErrorIs(t, err, frame.ErrCapacity, "scope capacity was not enforced")
	if err := admission.ValidateScope(original); err != nil {
		t.Fatalf("capacity refusal revoked the original scope: %v", err)
	}
	admission.FenceScope(original.ID())
	_, err = admission.OpenScope(t.Context(), "another")
	testcheck.ErrorIs(t, err, frame.ErrCapacity, "a fenced generation was evicted for a new scope")
	renewed, err := admission.OpenScope(t.Context(), original.ID())
	if err != nil || renewed.Generation() != original.Generation()+1 {
		t.Fatalf("original scope could not explicitly reopen at capacity: %v, %v", renewed, err)
	}
	testcheck.ErrorIs(t, admission.ValidateScope(original), framehost.ErrFenced, "reopening revived an old grant")
	if _, exists := admission.Scope("another"); exists {
		t.Fatal("refused scope left a partial record")
	}
}

func TestUseOwnerCapacityDoesNotEvictOriginalBusinessReferences(t *testing.T) {
	admission, err := framehost.NewAdmissionWithLimits(framehost.AdmissionLimits{MaxUseOwners: 1})
	testcheck.NoError(t, err)
	dependency := framehost.ReleaseRef{InstallationID: "original", Release: value.Hash([]byte("release"))}
	original := ownerHolding("consumer.original", dependency.Release)
	testcheck.NoError(t, admission.RegisterUseOwner(original))
	testcheck.ErrorIs(t, admission.RegisterUseOwner(ownerHolding("consumer.another")), frame.ErrCapacity, "new owner bypassed its capacity")
	retained, err := admission.Retained(t.Context(), "original")
	if err != nil || !slices.Equal(retained, []framehost.RetainedDependency{{OwnerID: original.ID, Dependency: dependency}}) {
		t.Fatalf("capacity refusal lost the original business reference: %+v, %v", retained, err)
	}
	testcheck.ErrorIs(t, admission.CheckUnused(t.Context(), "original"), framehost.ErrInUse, "capacity refusal made an original dependency appear unused")
}

func TestInstallationScopeCapacityIsCheckedBeforeTheDurableMutation(t *testing.T) {
	ctx := t.Context()
	admission, err := framehost.NewAdmissionWithLimits(framehost.AdmissionLimits{MaxScopes: 1})
	testcheck.NoError(t, err)
	store, err := sqlite.Open(ctx, sqlite.Config{Path: filepath.Join(t.TempDir(), "host.db"), Admission: admission})
	testcheck.NoError(t, err)
	t.Cleanup(func() { testcheck.Check(t, store.Close()) })
	host := testHost(t, framehost.Config{Authority: store})
	plugin := installNative(t, host, "original", framehost.Unit{
		Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo},
		Setup:       func(context.Context, framehost.Setup) ([]framehost.ExportValue, error) { return nil, nil },
	})
	_, err = host.Install(ctx, framehost.InstallationConfig{ID: "another", Plugin: plugin, Enabled: true})
	testcheck.ErrorIs(t, err, frame.ErrCapacity, "installation bypassed scope capacity")
	stored, err := store.Installations(ctx)
	if err != nil || len(stored) != 1 || stored[0].ID != "original" {
		t.Fatalf("scope refusal followed a partial durable commit: %+v, %v", stored, err)
	}
	if _, found := host.Installation("another"); found {
		t.Fatal("refused installation was locally published")
	}
	_, err = host.Install(ctx, framehost.InstallationConfig{ID: "disabled", Plugin: plugin})
	testcheck.NoError(t, err)
	testcheck.ErrorIs(t, host.Enable(ctx, "disabled"), frame.ErrCapacity, "enable bypassed scope capacity")
	stored, err = store.Installations(ctx)
	testcheck.NoError(t, err)
	for _, record := range stored {
		if record.ID == "disabled" && record.Enabled {
			t.Fatal("scope refusal durably enabled an installation")
		}
	}
	testcheck.NoError(t, host.Disable(ctx, "original"))
	if err := host.Enable(ctx, "original"); err != nil {
		t.Fatalf("original installation could not reopen its own scope: %v", err)
	}
	testcheck.NoError(t, host.Uninstall(ctx, "original"))
	testcheck.ErrorIs(t, host.Enable(ctx, "disabled"), frame.ErrCapacity, "uninstall erased a fenced generation")
	if _, err := host.Install(ctx, framehost.InstallationConfig{ID: "original", Plugin: plugin, Enabled: true}); err != nil {
		t.Fatalf("original identity could not reuse its retained scope record: %v", err)
	}
}

func TestRestorationChecksTheWholeScopeBudgetBeforeProjection(t *testing.T) {
	admission, err := framehost.NewAdmissionWithLimits(framehost.AdmissionLimits{MaxScopes: 1})
	testcheck.NoError(t, err)
	store := newRestorationStore()
	host := testHost(t, framehost.Config{Authority: durableDouble{InstallationStore: store, ExecutionProtection: acceptedProtection{}, admission: admission}})
	plugin, err := framehost.Define(framehost.Definition{
		Revision: value.Hash([]byte("restored")),
		Units: []framehost.Unit{{
			Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo},
			Setup:       func(context.Context, framehost.Setup) ([]framehost.ExportValue, error) { return nil, nil },
		}},
	})
	testcheck.NoError(t, err)
	records := []framehost.InstallationRecord{
		{ID: "first", Release: plugin.Revision(), Enabled: true},
		{ID: "second", Release: plugin.Revision(), Enabled: true},
	}
	store.setRecords(records...)
	testcheck.ErrorIs(t, host.Restore(t.Context(), []*framehost.Plugin{plugin}), frame.ErrCapacity, "restoration exceeded its original scope capacity")
	for _, record := range records {
		if _, found := host.Installation(record.ID); found {
			t.Fatalf("rejected restoration partially published %s", record.ID)
		}
	}
	store.setRecords(records[1:]...)
	if err := host.Restore(t.Context(), []*framehost.Plugin{plugin}); err != nil {
		t.Fatalf("rejected batch consumed scope capacity: %v", err)
	}
	if err := host.Restore(t.Context(), []*framehost.Plugin{plugin}); err != nil {
		t.Fatalf("same original restoration consumed another scope: %v", err)
	}
}

func TestNegativeAdmissionBudgetsAreRejected(t *testing.T) {
	for _, limits := range []framehost.AdmissionLimits{{MaxScopes: -1}, {MaxUseOwners: -1}} {
		if admission, err := framehost.NewAdmissionWithLimits(limits); !errors.Is(err, frame.ErrInvalid) || admission.Valid() {
			t.Fatalf("invalid admission budget was accepted: %v, %v", admission, err)
		}
	}
}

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

func TestScopeFencedDuringApprovalIsRefused(t *testing.T) {
	previous := runtime.GOMAXPROCS(1)
	defer runtime.GOMAXPROCS(previous)
	protection := &useRetirementProtection{releases: make(chan recordedUseRelease, 1)}
	host := testHost(t, framehost.Config{Authority: protectionAuthority(protection)})
	plugin := installNative(t, host, "approval-provider", framehost.Unit{
		Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo},
		Setup:       func(context.Context, framehost.Setup) ([]framehost.ExportValue, error) { return nil, nil },
	})
	owner, scope := ownerAndScope(t, host)
	protection.approve = func() (framehost.CommitState, error) {
		host.Admission().FenceScope(scope.ID())
		return framehost.Committed, nil
	}
	use, err := host.AcquireUnit(t.Context(), "realm", framehost.UnitRef{InstallationID: "approval-provider", Release: plugin.Revision(), UnitID: "main"}, framehost.UseConfig{Owner: owner, Scope: scope, ExecutionID: "original-execution"})
	t.Logf("scope valid=%v, acquired use=%t, acquire error=%v", host.Admission().ValidateScope(scope), use.Valid(), err)
	if use.Valid() || !errors.Is(err, framehost.ErrFenced) {
		t.Errorf("acquisition published authority after its original scope was fenced: use=%t, error=%v", use.Valid(), err)
	}
}

func TestScopeFencedDuringAcceptedReadDoesNotPrepare(t *testing.T) {
	previous := runtime.GOMAXPROCS(1)
	defer runtime.GOMAXPROCS(previous)
	entered, resume := make(chan struct{}), make(chan struct{})
	var accepted framehost.BindingSnapshot
	var reads, prepared atomic.Int64
	host := testHost(t, framehost.Config{ReadAcceptedBinding: func(context.Context, string, framehost.ScopeGrant) (framehost.BindingSnapshot, error) {
		if reads.Add(1) == 1 {
			close(entered)
			<-resume
		}
		return accepted.Clone(), nil
	}})
	plugin := installNative(t, host, "reader-provider", framehost.Unit{
		Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo},
		Setup: func(context.Context, framehost.Setup) ([]framehost.ExportValue, error) {
			prepared.Add(1)
			return nil, nil
		},
	})
	root := framehost.UnitRef{InstallationID: "reader-provider", Release: plugin.Revision(), UnitID: "main"}
	plan, err := host.PlanUnit(t.Context(), "", root, nil)
	testcheck.NoError(t, err)
	accepted, err = plan.Snapshot()
	testcheck.NoError(t, err)
	owner, scope := ownerAndScope(t, host)
	done := make(chan error, 1)
	go func() {
		_, err := host.AcquireRecord(t.Context(), "", "original-business-record", framehost.UseConfig{Owner: owner, Scope: scope})
		done <- err
	}()
	<-entered
	host.Admission().FenceScope(scope.ID())
	close(resume)
	err = <-done
	t.Logf("scope was fenced before original read returned; preparation calls=%d, acquire error=%v", prepared.Load(), err)
	if prepared.Load() != 0 || !errors.Is(err, framehost.ErrFenced) {
		t.Errorf("fenced accepted read did not refuse preparation: setups=%d, error=%v", prepared.Load(), err)
	}
}

func TestLifetimeWorkCapacityDoesNotCancelAcceptedWork(t *testing.T) {
	ctx := testContext(t)
	lifetime, err := frame.NewLifetimeWithLimits(context.Background(), frame.LifetimeLimits{MaxWork: 2, MaxResources: 1})
	testcheck.NoError(t, err)
	t.Cleanup(func() {
		if _, err := lifetime.Close(testContext(t)); err != nil {
			t.Error(err)
		}
	})
	type result struct {
		work frame.Work
		err  error
	}
	completed := make(chan result, 16)
	for range 16 {
		go func() {
			work, err := lifetime.Enter(ctx)
			completed <- result{work, err}
		}()
	}
	var accepted []frame.Work
	for range 16 {
		result := <-completed
		if result.err == nil {
			accepted = append(accepted, result.work)
		} else if !errors.Is(result.err, frame.ErrCapacity) {
			t.Fatalf("unexpected work refusal: %v", result.err)
		}
	}
	if len(accepted) != 2 {
		t.Fatalf("concurrent admission exceeded work budget: %d", len(accepted))
	}
	for _, work := range accepted {
		if err := work.Context().Err(); err != nil {
			t.Fatalf("capacity refusal canceled accepted work: %v", err)
		}
	}
	accepted[0].Finish()
	replacement, err := lifetime.Enter(ctx)
	if err != nil {
		t.Fatalf("original completion did not release work capacity: %v", err)
	}
	replacement.Finish()
	accepted[1].Finish()
}

func TestLifetimeResourceCapacityWaitsForOriginalProof(t *testing.T) {
	ctx := testContext(t)
	lifetime, err := frame.NewLifetimeWithLimits(context.Background(), frame.LifetimeLimits{MaxWork: 1, MaxResources: 1})
	testcheck.NoError(t, err)
	var originalCloses, rejectedCloses atomic.Int64
	original, err := lifetime.Own(frame.Resource{Name: "original", Close: func(context.Context) (frame.ReleaseState, error) {
		originalCloses.Add(1)
		return frame.ResourceUnconfirmed, nil
	}})
	testcheck.NoError(t, err)
	rejected := frame.Resource{Name: "new", Close: func(context.Context) (frame.ReleaseState, error) {
		rejectedCloses.Add(1)
		return frame.ResourceReleased, nil
	}}
	_, err = lifetime.Own(rejected)
	testcheck.ErrorIs(t, err, frame.ErrCapacity, "resource capacity was not enforced")
	work, err := lifetime.Enter(ctx)
	testcheck.NoError(t, err)
	_, err = work.Own(rejected)
	testcheck.ErrorIs(t, err, frame.ErrCapacity, "work ownership bypassed the resource budget")
	if originalCloses.Load() != 0 || rejectedCloses.Load() != 0 {
		t.Fatal("capacity admission evicted or closed a resource")
	}
	testcheck.NoError(t, original.ConfirmReleased(nil))
	pending, err := lifetime.Own(frame.Resource{Name: "pending", Close: func(context.Context) (frame.ReleaseState, error) {
		originalCloses.Add(1)
		return frame.ResourceUnconfirmed, nil
	}})
	if err != nil {
		t.Fatalf("original proof did not release capacity: %v", err)
	}
	closing := lifetime.BeginClose(frame.ErrClosed)
	_, err = work.Own(rejected)
	testcheck.ErrorIs(t, err, frame.ErrCapacity, "closing work dropped an unconfirmed resource to admit another")
	work.Finish()
	first, err := closing.Wait(ctx)
	if !errors.Is(err, frame.ErrUnconfirmedRelease) || first.Released || len(first.Pending) != 1 || first.Pending[0] != "pending" || originalCloses.Load() != 1 {
		t.Fatalf("original unknown resource was lost: %+v, %v; closes=%d", first, err, originalCloses.Load())
	}
	testcheck.NoError(t, pending.ConfirmReleased(nil))
	final, err := closing.WaitReleased(ctx)
	if err != nil || !final.Released || final.ID != first.ID || originalCloses.Load() != 1 {
		t.Fatalf("proof did not finish the original retirement: %+v, %v", final, err)
	}
}

func TestHostUseCapacityIncludesUnconfirmedRetirement(t *testing.T) {
	ctx := testContext(t)
	host := testHost(t, framehost.Config{Limits: framehost.Limits{MaxUses: 1}})
	point, _ := framehost.NewPoint[string, string]("example.capacity", "1")
	testcheck.NoError(t, host.Register(point))
	plugin := installNative(t, host, "provider", framehost.Unit{
		Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo, Exports: []framehost.ExportDeclaration{{Name: "value", Contract: point.Ref()}}},
		Setup: func(context.Context, framehost.Setup) ([]framehost.ExportValue, error) {
			return []framehost.ExportValue{framehost.Offer("value", point).Value("metadata", "original")}, nil
		},
	})
	_, err := host.Activate(ctx, source("provider", plugin, "main", "value", point.Ref()))
	testcheck.NoError(t, err)
	snapshot, err := host.Snapshot(ctx, point.Ref())
	testcheck.NoError(t, err)
	candidates, err := framehost.Candidates(snapshot, point)
	testcheck.NoError(t, err)
	selection, err := framehost.Select(snapshot, point, "original@1", candidates[0])
	testcheck.NoError(t, err)
	plan, err := framehost.Capture(snapshot, selection.Ref())
	testcheck.NoError(t, err)
	owner, scope := ownerAndScope(t, host)
	config := framehost.UseConfig{Owner: owner, Scope: scope}
	use, err := host.Acquire(ctx, plan, config)
	testcheck.NoError(t, err)
	_, err = host.Acquire(ctx, plan, config)
	testcheck.ErrorIs(t, err, frame.ErrCapacity, "new Use exceeded the Host budget")
	testcheck.NoError(t, framehost.Borrow(ctx, use, selection, func(_ context.Context, values []string) error {
		if len(values) != 1 || values[0] != "original" {
			t.Fatal("capacity refusal changed the original Use")
		}
		return nil
	}))
	var closes atomic.Int64
	resource, err := use.Lifetime().Own(frame.Resource{Name: "browser object", Close: func(context.Context) (frame.ReleaseState, error) {
		closes.Add(1)
		return frame.ResourceUnconfirmed, nil
	}})
	testcheck.NoError(t, err)
	outcome, err := use.Close(ctx)
	if !errors.Is(err, frame.ErrUnconfirmedRelease) || outcome.Released || closes.Load() != 1 {
		t.Fatalf("uncertain Use retirement became final: %+v, %v", outcome, err)
	}
	_, err = host.Acquire(ctx, plan, config)
	testcheck.ErrorIs(t, err, frame.ErrCapacity, "unknown Use released its capacity")
	testcheck.NoError(t, resource.ConfirmReleased(nil))
	_, err = use.Lifetime().BeginClose(frame.ErrClosed).WaitReleased(ctx)
	testcheck.NoError(t, err)
	_, err = use.Close(ctx)
	testcheck.NoError(t, err)
	next, err := host.Acquire(ctx, plan, config)
	if err != nil {
		t.Fatalf("settled original Use did not release capacity: %v", err)
	}
	if next.ID() == use.ID() || closes.Load() != 1 {
		t.Fatal("new admission reused or restarted the retired Use")
	}
}

func TestWatchCapacityRefusesNewStreamsWithoutEvictingOriginal(t *testing.T) {
	ctx := testContext(t)
	host := testHost(t, framehost.Config{Limits: framehost.Limits{MaxWatches: 1, WatchBuffer: 1}})
	point, _ := framehost.NewPoint[string, string]("example.watched", "1")
	testcheck.NoError(t, host.Register(point))
	_, original, err := host.Watch(ctx, point.Ref())
	testcheck.NoError(t, err)
	defer original.Close()
	if snapshot, watch, err := host.Watch(ctx, point.Ref()); !errors.Is(err, frame.ErrCapacity) || snapshot != (framehost.Snapshot{}) || watch.Valid() {
		t.Fatalf("watch capacity admitted a partial stream: %v, %v, %v", snapshot, watch, err)
	}
	plugin := installNative(t, host, "watched", framehost.Unit{
		Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo, Exports: []framehost.ExportDeclaration{{Name: "value", Contract: point.Ref()}}},
		Setup: func(context.Context, framehost.Setup) ([]framehost.ExportValue, error) {
			return []framehost.ExportValue{framehost.Offer("value", point).Value("metadata", "value")}, nil
		},
	})
	_, err = host.Activate(ctx, source("watched", plugin, "main", "value", point.Ref()))
	testcheck.NoError(t, err)
	select {
	case change, open := <-original.Changes():
		if !open || change.Contract != point.Ref() || change.Revision == 0 {
			t.Fatalf("capacity refusal evicted the original watch: %+v, open=%v", change, open)
		}
	case <-ctx.Done():
		t.Fatal("original watch stopped observing")
	}
	original.Close()
	_, next, err := host.Watch(ctx, point.Ref())
	if err != nil {
		t.Fatalf("watch closure did not release capacity: %v", err)
	}
	next.Close()
}

func TestNegativeCoreBudgetsAreRejected(t *testing.T) {
	for _, limits := range []frame.LifetimeLimits{{MaxWork: -1}, {MaxResources: -1}} {
		if lifetime, err := frame.NewLifetimeWithLimits(t.Context(), limits); !errors.Is(err, frame.ErrInvalid) || lifetime.Valid() {
			t.Fatalf("invalid lifetime budget was accepted: %v, %v", lifetime, err)
		}
	}
	for _, config := range []framehost.Config{{Limits: framehost.Limits{MaxUses: -1}}, {Limits: framehost.Limits{MaxWatches: -1}}} {
		if host, err := framehost.New(t.Context(), config); !errors.Is(err, frame.ErrInvalid) || host.Valid() {
			t.Fatalf("invalid Host budget was accepted: %v, %v", host, err)
		}
	}
}

func TestHostResourceCapacityRefusalClosesItsOriginalUnpublishedUse(t *testing.T) {
	ctx := testContext(t)
	hostLifetime, err := frame.NewLifetimeWithLimits(context.Background(), frame.LifetimeLimits{MaxResources: 1})
	testcheck.NoError(t, err)
	host := testHost(t, framehost.Config{Lifetime: hostLifetime})
	contract, _ := framehost.NewContract[string]("example.host-resource-budget", "1")
	testcheck.NoError(t, host.Register(contract))
	root := optionalExport(t, host, contract, "provider")
	binding, err := host.Activate(ctx, root)
	testcheck.NoError(t, err)
	owner := frame.NewLifetime(context.Background())
	scope, err := host.Admission().OpenScope(ctx, "capacity-owner")
	testcheck.NoError(t, err)
	_, err = host.Acquire(ctx, binding, framehost.UseConfig{Owner: owner, Scope: scope})
	testcheck.ErrorIs(t, err, frame.ErrCapacity, "Host resource budget did not reject the new Use")
	outcome, err := owner.BeginClose(frame.ErrClosed).WaitReleased(ctx)
	if err != nil || !outcome.Released || len(outcome.Failures) != 0 {
		t.Fatalf("admission refusal became a fabricated cleanup failure: %+v, %v", outcome, err)
	}
}

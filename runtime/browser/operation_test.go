package browser

import (
	"context"
	"errors"
	"net/http"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Tangerg/frame/internal/testcheck"
	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/runtime/sqlite"
	"github.com/Tangerg/frame/sdk/go"
)

type receiptWaitContext struct {
	context.Context
	entered func()
}

func (c receiptWaitContext) Done() <-chan struct{} {
	c.entered()
	return c.Context.Done()
}

func TestArchiveRetryKeepsOneControlSlot(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	store, err := sqlite.Open(ctx, sqlite.Config{Path: filepath.Join(t.TempDir(), "state.sqlite"), Admission: framehost.NewAdmission()})
	testcheck.NoError(t, err)
	defer store.Close()
	bridge := &Bridge{
		store:      store,
		config:     BridgeConfig{MaxPending: 2},
		operations: make(map[string]*operationSlot),
	}
	const originalID = "original"
	original, _, err := bridge.begin(ctx, originalID, controlRequestIdentity{
		Kind: acquireOperation, Realm: framehost.RealmID("realm"),
	}, func(*controlOperation) error { return nil })
	testcheck.NoError(t, err)
	testcheck.NoError(t, bridge.reserveReceipt(ctx, original))
	// An interrupted archive leaves the original result and its durable reservation.
	original.conclude(captureControlFailure(framehost.ErrUnavailable))
	close(original.done)

	locked, release := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	reading := make(chan error, 1)
	go func() {
		reading <- store.Read(ctx, func(sqlite.Reader) error { close(locked); <-release; return nil })
	}()
	testcheck.Await(t, ctx, locked, "locked")
	lookup := func(ctx context.Context, id string) error {
		bridge.mu.Lock()
		defer bridge.mu.Unlock()
		_, err := bridge.operationLocked(ctx, id)
		return err
	}
	start := func(id string) <-chan error {
		t.Helper()
		waiting := make(chan struct{})
		result := make(chan error, 1)
		observation := receiptWaitContext{ctx, sync.OnceFunc(func() { close(waiting) })}
		go func() { result <- lookup(observation, id) }()
		select {
		case <-waiting:
		case err := <-result:
			t.Fatalf("lookup %s failed before entering SQLite: %v", id, err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		return result
	}
	retry := start(originalID)
	independent := start("independent")
	testcheck.ErrorIs(t, lookup(ctx, "over-capacity"), frame.ErrCapacity, "third independent control identity")
	unblock()
	for _, done := range []<-chan error{reading, retry, independent} {
		testcheck.NoError(t, <-done)
	}
	_, err = store.RealmReceipt(ctx, originalID)
	testcheck.ErrorIs(t, err, nil, "retry did not archive the original operation")
}

func TestGrantReplayWaitsForTheOriginalArchive(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		operation := &controlOperation{controlRequestIdentity: controlRequestIdentity{Kind: acquireOperation}, done: make(chan struct{})}
		operation.acceptGrant(UseGrant{ID: "original"})
		completed := make(chan UseGrant, 1)
		go func() {
			grant, err := operation.replayGrant(t.Context())
			testcheck.Check(t, err)
			completed <- grant
		}()
		synctest.Wait()
		testcheck.Equal(t, len(completed), 0, "replay returned before the archive attempt completed")
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		_, err := operation.replayGrant(ctx)
		testcheck.ErrorIs(t, err, context.Canceled, "cancelled observer")
		close(operation.done)
		if grant := <-completed; grant.ID != "original" {
			t.Fatalf("replay lost the original grant: %+v", grant)
		}
		for range 32 {
			grant, err := operation.replayGrant(ctx)
			if err != nil || grant.ID != "original" {
				t.Fatalf("observer cancellation hid the archived grant: %+v, %v", grant, err)
			}
		}
	})
}

func originalTestPublication(t *testing.T) Publication {
	t.Helper()
	point, err := frame.NewPoint[string, Object]("test.publication", "1")
	testcheck.NoError(t, err)
	return Publication{ID: "publication", OperationID: "operation", Object: ObjectRef{
		ObjectID: "original", Export: LocalExport{InstanceID: "execution", Name: "entry", Contract: point.Ref()},
	}}
}

func TestReceiptRejectsContradictoryBusinessResults(t *testing.T) {
	realm := framehost.RealmID("realm")
	grant := UseGrant{OperationID: "operation", ID: "use", Realm: realm}
	publication := originalTestPublication(t)
	missingOwner, different := publication, publication
	missingOwner.Object, different.OperationID = ObjectRef{}, "other"
	accepted := PublicationResult{Decision: Accepted, Publication: &publication}
	for _, test := range []struct {
		name    string
		receipt controlReceipt
	}{
		{"acquisition_without_grant", controlReceipt{controlRequestIdentity: controlRequestIdentity{Kind: acquireOperation, Realm: realm}}},
		{"grant_and_failure", controlReceipt{controlRequestIdentity: controlRequestIdentity{Kind: acquireOperation, Realm: realm}, Grant: &grant, Failures: []string{closedFailure}}},
		{"grant_and_publication", controlReceipt{controlRequestIdentity: controlRequestIdentity{Kind: acquireOperation, Realm: realm}, Grant: &grant, Publication: &accepted}},
		{"grant_from_other_operation", controlReceipt{controlRequestIdentity: controlRequestIdentity{Kind: acquireOperation, Realm: realm}, Grant: &UseGrant{OperationID: "other", ID: "use", Realm: realm}}},
		{"stored_approval_token", controlReceipt{controlRequestIdentity: controlRequestIdentity{Kind: acquireOperation, Realm: realm}, Grant: &UseGrant{OperationID: "operation", ID: "use", Realm: realm, ApprovalToken: "competing-token"}}},
		{"publication_with_grant", controlReceipt{controlRequestIdentity: controlRequestIdentity{Kind: publishOperation, Realm: realm}, Grant: &grant}},
		{"publication_without_result", controlReceipt{controlRequestIdentity: controlRequestIdentity{Kind: publishOperation, Realm: realm}}},
		{"publication_without_object", controlReceipt{controlRequestIdentity: controlRequestIdentity{Kind: publishOperation, Realm: realm}, Publication: &PublicationResult{Decision: Accepted}}},
		{"publication_and_refusal", controlReceipt{controlRequestIdentity: controlRequestIdentity{Kind: publishOperation, Realm: realm}, Publication: &PublicationResult{Decision: Accepted, Publication: &publication, Problem: "refused"}}},
		{"publication_without_owner", controlReceipt{controlRequestIdentity: controlRequestIdentity{Kind: publishOperation, Realm: realm}, Publication: &PublicationResult{Decision: Accepted, Publication: &missingOwner}}},
		{"publication_from_other_operation", controlReceipt{controlRequestIdentity: controlRequestIdentity{Kind: publishOperation, Realm: realm}, Publication: &PublicationResult{Decision: Accepted, Publication: &different}}},
		{"refusal_with_object", controlReceipt{controlRequestIdentity: controlRequestIdentity{Kind: publishOperation, Realm: realm}, Publication: &PublicationResult{Decision: Rejected, Publication: &publication, Problem: "refused"}}},
		{"empty_refusal", controlReceipt{controlRequestIdentity: controlRequestIdentity{Kind: publishOperation, Realm: realm}, Publication: &PublicationResult{Decision: Rejected}}},
		{"unknown_is_not_a_business_result", controlReceipt{controlRequestIdentity: controlRequestIdentity{Kind: publishOperation, Realm: realm}, Publication: &PublicationResult{Decision: Unknown}}},
		{"unknown_kind", controlReceipt{controlRequestIdentity: controlRequestIdentity{Kind: "unknown", Realm: realm}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			operation, err := test.receipt.operation("operation", &realmSigner{})
			if operation != nil || !errors.Is(err, sqlite.ErrConflict) {
				t.Fatalf("contradictory receipt became an operation: %+v, %v", operation, err)
			}
		})
	}
}

func TestDeliveryUncertaintyCannotReplaceBusinessResult(t *testing.T) {
	realm := framehost.RealmID("realm")
	publication := originalTestPublication(t)
	for _, test := range []struct {
		name   string
		kind   operationKind
		settle func(*controlOperation)
		check  func(*testing.T, *controlOperation)
	}{
		{
			"acquired", acquireOperation,
			func(operation *controlOperation) {
				operation.acceptGrant(UseGrant{OperationID: "operation", ID: "use", Realm: realm, Objects: []ObjectRef{{ObjectID: "object"}}})
			},
			func(t *testing.T, operation *controlOperation) {
				grant, err := operation.grantResult()
				if err != nil || grant.ID != "use" || len(grant.Objects) != 1 || grant.Objects[0].ObjectID != "object" {
					t.Fatalf("grant was replaced: %+v, %v", grant, err)
				}
				grant.Objects[0].ObjectID = "changed-observation"
			},
		},
		{
			"published", publishOperation,
			func(operation *controlOperation) {
				operation.acceptPublication(publication)
			},
			func(t *testing.T, operation *controlOperation) {
				result, err := operation.publicationResult()
				if err != nil || result.Decision != Accepted || result.Publication == nil || result.Publication.ID != "publication" {
					t.Fatalf("publication was replaced: %+v, %v", result, err)
				}
				result.Publication.ID = "changed-observation"
			},
		},
		{
			"refused", publishOperation,
			func(operation *controlOperation) { operation.rejectPublication("refused") },
			func(t *testing.T, operation *controlOperation) {
				result, err := operation.publicationResult()
				if err != nil || result.Decision != Rejected || result.Problem != "refused" || result.Publication != nil {
					t.Fatalf("refusal was replaced: %+v, %v", result, err)
				}
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			operation := &controlOperation{controlRequestIdentity: controlRequestIdentity{Kind: test.kind, Realm: realm}}
			test.settle(operation)
			testcheck.ErrorIs(t, operation.conclude(captureControlFailure(sqlite.ErrIndeterminate)), sqlite.ErrIndeterminate, "delivery failure disappeared")
			test.check(t, operation)
			receipt := operation.receipt()
			if len(receipt.Failures) != 0 {
				t.Fatalf("delivery failure became business refusal: %v", receipt.Failures)
			}
			restored, err := receipt.operation("operation", &realmSigner{})
			testcheck.NoError(t, err)
			test.check(t, restored)
			test.check(t, operation)
			if receipt.Grant != nil {
				receipt.Grant.Objects[0].ObjectID = "changed-receipt"
			}
			test.check(t, operation)
		})
	}
}

func TestInterruptedOperationCannotBecomeSuccessful(t *testing.T) {
	for _, kind := range []operationKind{acquireOperation, acquirePlanOperation, publishOperation} {
		t.Run(string(kind), func(t *testing.T) {
			operation := &controlOperation{controlRequestIdentity: controlRequestIdentity{Kind: kind, Realm: framehost.RealmID("realm")}}
			testcheck.ErrorIs(t, operation.conclude(nil), sqlite.ErrIndeterminate, "unfinished operation appeared successful")
			restored, err := operation.receipt().operation("operation", &realmSigner{})
			testcheck.NoError(t, err)
			if kind == publishOperation {
				_, err = restored.replayPublication(t.Context())
			} else {
				_, err = restored.replayGrant(t.Context())
			}
			testcheck.ErrorIs(t, err, sqlite.ErrIndeterminate, "unfinished operation restored as success")
		})
	}
}

func TestReceiptKeepsEveryCategoryAndHTTPProjectsTheFirst(t *testing.T) {
	causes := []error{
		frame.ErrInvalid, frame.ErrClosed, framehost.ErrStaleBinding, framehost.ErrUnavailable,
		framehost.ErrInUse, framehost.ErrAmbiguous, framehost.ErrDependencyCycle, frame.ErrContractMismatch,
		framehost.ErrRecoveryRequired, framehost.ErrFenced, frame.ErrCapacity, framehost.ErrResyncRequired,
		frame.ErrUnconfirmedRelease, sqlite.ErrConflict, context.Canceled, context.DeadlineExceeded,
		sqlite.ErrIndeterminate,
	}
	codes := captureReceiptFailures(errors.Join(causes...))
	restored, err := restoreControlFailure(codes)
	testcheck.NoError(t, err)
	testcheck.Equal(t, len(codes), len(causes), "receipt discarded a category")
	for _, cause := range causes {
		if !errors.Is(restored, cause) {
			t.Fatalf("receipt lost %v", cause)
		}
	}
	joined := captureReceiptFailures(errors.Join(captureControlFailure(framehost.ErrStaleBinding), frame.ErrCapacity))
	if !slices.Contains(joined, staleBindingFailure) || !slices.Contains(joined, capacityFailure) {
		t.Fatalf("secondary failure discarded the original categories: %v", joined)
	}

	for _, test := range []struct {
		name    string
		cause   error
		code    string
		status  int
		refuses bool
	}{
		{"stale binding", framehost.ErrStaleBinding, staleBindingFailure, http.StatusConflict, true},
		{"contract mismatch", frame.ErrContractMismatch, contractMismatchFailure, http.StatusConflict, true},
		{"unconfirmed close", frame.ErrUnconfirmedRelease, closeUnconfirmedFailure, http.StatusConflict, false},
		{"invalid identity", errors.Join(frame.ErrInvalid, sqlite.ErrConflict), "invalid_plan", http.StatusBadRequest, true},
		{"every category", errors.Join(causes...), unknownReceiptFailure, http.StatusServiceUnavailable, false},
		{"unknown after refusal", errors.Join(captureControlFailure(framehost.ErrStaleBinding), sqlite.ErrIndeterminate), unknownReceiptFailure, http.StatusServiceUnavailable, false},
		{"uncomparable cause", opaqueControlFailure{"private diagnostic"}, unknownReceiptFailure, http.StatusServiceUnavailable, false},
	} {
		problem := classifyProblem(test.cause)
		if problem.code != test.code || problem.status != test.status || problem.refuses != test.refuses {
			t.Errorf("%s: HTTP projection = %+v", test.name, problem)
		}
	}
}

func TestReceiptFailureAdmissionRejectsAliasesAndDuplicateCategories(t *testing.T) {
	for _, codes := range [][]string{
		nil, {}, {"stale"}, {"contract"}, {"unconfirmed"}, {"recovery"}, {"resync"}, {"unknown"},
		{"future_category"}, {staleBindingFailure, staleBindingFailure},
	} {
		if _, err := restoreControlFailure(codes); !errors.Is(err, sqlite.ErrConflict) {
			t.Fatalf("unadmitted receipt categories were accepted: %v", codes)
		}
	}
	codes := []string{contractMismatchFailure, staleBindingFailure}
	restored, err := restoreControlFailure(codes)
	testcheck.NoError(t, err)
	codes[0] = "changed"
	projected := captureReceiptFailures(restored)
	projected[0] = "changed"
	if !errors.Is(restored, frame.ErrContractMismatch) || slices.Contains(captureReceiptFailures(restored), "changed") {
		t.Fatal("caller mutation changed an admitted failure")
	}
	if captureControlFailure(nil) != nil || captureReceiptFailures(nil) != nil {
		t.Fatal("success acquired a failure classification")
	}
}

type opaqueControlFailure []string

func (opaqueControlFailure) Error() string { panic("diagnostic must not be formatted") }

func TestReceiptLookupCancellationBelongsToTheObserver(t *testing.T) {
	for _, scenario := range []struct {
		name     string
		archived bool
	}{
		{name: "lookup", archived: true},
		{name: "archive retry"},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			store, err := sqlite.Open(ctx, sqlite.Config{Path: filepath.Join(t.TempDir(), "state.sqlite"), Admission: framehost.NewAdmission()})
			testcheck.NoError(t, err)
			defer store.Close()
			bridge := &Bridge{store: store, config: BridgeConfig{MaxPending: 1}, operations: make(map[string]*operationSlot)}
			const id = "original"
			identity := controlRequestIdentity{Kind: acquireOperation, Realm: framehost.RealmID("realm")}
			original, _, err := bridge.begin(ctx, id, identity, func(*controlOperation) error { return nil })
			testcheck.NoError(t, err)
			testcheck.NoError(t, bridge.reserveReceipt(ctx, original))
			if scenario.archived {
				testcheck.ErrorIs(t, bridge.finish(ctx, original, framehost.ErrUnavailable), framehost.ErrUnavailable, "archived refusal")
			} else {
				original.conclude(captureControlFailure(framehost.ErrUnavailable))
				close(original.done)
			}

			locked, release := make(chan struct{}), make(chan struct{})
			unblock := sync.OnceFunc(func() { close(release) })
			defer unblock()
			reading := make(chan error, 1)
			go func() {
				reading <- store.Read(ctx, func(sqlite.Reader) error { close(locked); <-release; return nil })
			}()
			testcheck.Await(t, ctx, locked, "SQLite did not lock the original connection")

			type observation struct {
				operation *controlOperation
				err       error
			}
			start := func(parent context.Context) <-chan observation {
				t.Helper()
				entered, result := make(chan struct{}), make(chan observation, 1)
				wait := receiptWaitContext{parent, sync.OnceFunc(func() { close(entered) })}
				go func() {
					bridge.mu.Lock()
					op, err := bridge.operationLocked(wait, id)
					bridge.mu.Unlock()
					result <- observation{op, err}
				}()
				testcheck.Await(t, ctx, entered, "observer did not wait for the original receipt")
				return result
			}

			firstCtx, abandon := context.WithCancel(ctx)
			defer abandon()
			first, second := start(firstCtx), start(ctx)
			abandon()
			interrupted := testcheck.Await(t, ctx, first, "cancelled observer did not return")
			testcheck.ErrorIs(t, interrupted.err, context.Canceled, "first observer owns its cancellation")
			unblock()
			testcheck.NoError(t, testcheck.Await(t, ctx, reading, "SQLite was not released"))
			observed := testcheck.Await(t, ctx, second, "live observer did not see the receipt")
			testcheck.NoError(t, observed.err)
			if observed.operation == nil || observed.operation.controlRequestIdentity != identity {
				t.Fatalf("live observer lost the original receipt: %+v", observed.operation)
			}
			if !scenario.archived && observed.operation != original {
				t.Fatal("retry replaced the original settled operation")
			}
			_, err = store.RealmReceipt(ctx, id)
			testcheck.NoError(t, err)
		})
	}
}

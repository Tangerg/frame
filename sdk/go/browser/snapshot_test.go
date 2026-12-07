package browser_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/sdk/go"
	"github.com/Tangerg/frame/sdk/go/browser"
	framehost "github.com/Tangerg/frame/sdk/go/host"
	"github.com/Tangerg/frame/sdk/go/sqlite"
	"github.com/Tangerg/frame/sdk/go/value"
)

func snapshotRequest(points ...string) browser.SnapshotRequest {
	return browser.SnapshotRequest{OperationID: rand.Text(), Points: points}
}

func snapshotBridge(t *testing.T) (*bridgeEnvironment, *browser.Bridge) {
	t.Helper()
	e := openBridge(t, filepath.Join(t.TempDir(), "store.db"), true)
	bridge, err := browser.NewBridge(t.Context(), browser.BridgeConfig{Host: e.host, Source: testModules{}, Points: []framehost.ContractRef{e.first.Ref()}, MaxPending: 2})
	testcheck.NoError(t, err)
	return e, bridge
}

func TestSnapshotCapacityCountsLeasesInsteadOfPoints(t *testing.T) {
	e := openConfiguredBridge(t, filepath.Join(t.TempDir(), "state.sqlite"), true, func(config *browser.BridgeConfig) { config.MaxPending = 1 })
	credentials, err := e.bridge.OpenRealm(e.ctx, "one", "0123456789abcdef0123456789abcdef")
	testcheck.NoError(t, err)
	request := snapshotRequest(e.first.Ref().Name, e.second.Ref().Name)
	snapshot, err := e.bridge.Snapshot(e.ctx, credentials.Token, request)
	if err != nil || len(snapshot.Points) != 2 {
		t.Fatalf("one lease could not capture two registered Points: %+v %v", snapshot, err)
	}
	_, err = e.bridge.Snapshot(e.ctx, credentials.Token, snapshotRequest(e.first.Ref().Name))
	testcheck.ErrorIs(t, err, frame.ErrCapacity, "live lease did not occupy its original slot")
	testcheck.NoError(t, e.bridge.CloseSnapshot(e.ctx, credentials.Token, request.OperationID))
	_, err = e.bridge.Snapshot(e.ctx, credentials.Token, snapshotRequest(e.first.Ref().Name, e.second.Ref().Name))
	testcheck.ErrorIs(t, err, nil, "released lease did not return capacity")
}

type lostSnapshotResponse struct {
	header http.Header
	body   []byte
}

func (w *lostSnapshotResponse) Header() http.Header { return w.header }
func (w *lostSnapshotResponse) WriteHeader(int)     {}
func (w *lostSnapshotResponse) Write(body []byte) (int, error) {
	w.body = append(w.body, body...)
	return 0, errors.New("response lost before reaching the caller")
}

func TestLostSnapshotResponseReplaysOriginalLeaseWithoutTakingAnotherRealmSlot(t *testing.T) {
	e, bridge := snapshotBridge(t)
	first, err := bridge.OpenRealm(e.ctx, "first", "0123456789abcdef0123456789abcdef")
	testcheck.NoError(t, err)
	other, err := bridge.OpenRealm(e.ctx, "other", "abcdef0123456789abcdef0123456789")
	testcheck.NoError(t, err)
	input := snapshotRequest(e.first.Ref().Name)
	body, err := json.Marshal(struct {
		Method string                  `json:"method"`
		Input  browser.SnapshotRequest `json:"input"`
	}{"snapshot", input})
	testcheck.NoError(t, err)
	var original browser.Snapshot
	for range 3 {
		request := httptest.NewRequest(http.MethodPost, "/control", bytes.NewReader(body))
		request.Header.Set("Authorization", "Bearer "+first.Token)
		lost := &lostSnapshotResponse{header: make(http.Header)}
		bridge.Handler().ServeHTTP(lost, request)
		if err := json.Unmarshal(lost.body, &original); err != nil || original.ID != input.OperationID {
			t.Fatalf("lost response = %s, %v", lost.body, err)
		}
	}
	replayed, err := bridge.Snapshot(e.ctx, first.Token, input)
	if err != nil || !reflect.DeepEqual(replayed, original) {
		t.Fatalf("original capture was replaced: %+v, %v", replayed, err)
	}
	_, err = bridge.Snapshot(e.ctx, other.Token, snapshotRequest(e.first.Ref().Name))
	testcheck.ErrorIs(t, err, nil, "one lost capture consumed another Realm's capacity")
	_, err = bridge.Snapshot(e.ctx, first.Token, snapshotRequest(e.first.Ref().Name))
	testcheck.ErrorIs(t, err, frame.ErrCapacity, "two live leases did not enforce the configured limit")
	testcheck.NoError(t, bridge.CloseSnapshot(e.ctx, first.Token, input.OperationID))
	_, err = bridge.Snapshot(e.ctx, first.Token, input)
	testcheck.ErrorIs(t, err, frame.ErrClosed, "closed operation recaptured a lease")
}

func TestSnapshotOperationPreservesProvenanceAndRejectsChangedRequests(t *testing.T) {
	e := openBridge(t, filepath.Join(t.TempDir(), "store.db"), true)
	e.start("snapshot-owner")
	input := snapshotRequest(e.first.Ref().Name, e.second.Ref().Name)
	original, err := e.bridge.Snapshot(e.ctx, e.credentials.Token, input)
	testcheck.NoError(t, err)
	replayed, err := e.bridge.Snapshot(e.ctx, e.credentials.Token, input)
	if err != nil || !reflect.DeepEqual(replayed, original) {
		t.Fatalf("retry changed original candidate provenance: %+v, %v", replayed, err)
	}
	original.Points[0].Candidates[0].Token = "caller-mutated"
	again, err := e.bridge.Snapshot(e.ctx, e.credentials.Token, input)
	if err != nil || !reflect.DeepEqual(again, replayed) {
		t.Fatalf("returned projection changed the owned lease: %+v, %v", again, err)
	}
	changed := input
	changed.Points = []string{e.second.Ref().Name}
	_, err = e.bridge.Snapshot(e.ctx, e.credentials.Token, changed)
	testcheck.ErrorIs(t, err, sqlite.ErrConflict, "changed capture reused original identity")
	other, err := e.bridge.OpenRealm(e.ctx, "other", "abcdef0123456789abcdef0123456789")
	testcheck.NoError(t, err)
	for _, closeOriginal := range []bool{false, true} {
		if closeOriginal {
			testcheck.NoError(t, e.bridge.CloseSnapshot(e.ctx, e.credentials.Token, input.OperationID))
		}
		_, err := e.bridge.Snapshot(e.ctx, other.Token, input)
		testcheck.ErrorIs(t, err, framehost.ErrFenced, "another Realm observed original capture")
		testcheck.ErrorIs(t, e.bridge.CloseSnapshot(e.ctx, other.Token, input.OperationID), framehost.ErrFenced, "another Realm closed original capture")
	}
}

func TestSnapshotConcurrentRetriesShareOneCapture(t *testing.T) {
	e, bridge := snapshotBridge(t)
	credentials, err := bridge.OpenRealm(e.ctx, "capture", "0123456789abcdef0123456789abcdef")
	testcheck.NoError(t, err)
	input := snapshotRequest(e.first.Ref().Name)
	start := make(chan struct{})
	var calls sync.WaitGroup
	for range 8 {
		calls.Go(func() {
			<-start
			capture, err := bridge.Snapshot(e.ctx, credentials.Token, input)
			if err != nil || capture.ID != input.OperationID {
				t.Errorf("retry = %+v, %v", capture, err)
			}
		})
	}
	close(start)
	calls.Wait()
	_, err = bridge.Snapshot(e.ctx, credentials.Token, snapshotRequest(e.first.Ref().Name))
	testcheck.ErrorIs(t, err, nil, "concurrent retries consumed another lease")
}

func TestSnapshotCloseBeforeCapturePreventsLateCreation(t *testing.T) {
	e, bridge := snapshotBridge(t)
	credentials, err := bridge.OpenRealm(e.ctx, "capture", "0123456789abcdef0123456789abcdef")
	testcheck.NoError(t, err)
	for range 8 {
		input := snapshotRequest(e.first.Ref().Name)
		testcheck.NoError(t, bridge.CloseSnapshot(e.ctx, credentials.Token, input.OperationID))
		_, err := bridge.Snapshot(e.ctx, credentials.Token, input)
		testcheck.ErrorIs(t, err, frame.ErrClosed, "delayed capture revived closed identity")
	}
	_, err = bridge.Snapshot(e.ctx, credentials.Token, snapshotRequest(e.first.Ref().Name))
	testcheck.ErrorIs(t, err, nil, "completed closes consumed live capacity")
}

func TestBridgeSealingRealmReleasesUnconsumedSnapshots(t *testing.T) {
	e, bridge := snapshotBridge(t)
	original, err := bridge.OpenRealm(e.ctx, "original", "0123456789abcdef0123456789abcdef")
	testcheck.NoError(t, err)
	next, err := bridge.OpenRealm(e.ctx, "next", "abcdef0123456789abcdef0123456789")
	testcheck.NoError(t, err)
	local := snapshotRequest(e.first.Ref().Name)
	snapshot, err := bridge.Snapshot(e.ctx, original.Token, local)
	if err != nil || len(snapshot.Points) != 1 || len(snapshot.Points[0].Candidates) != 0 {
		t.Fatalf("empty selection snapshot = %+v, %v", snapshot, err)
	}
	foreign := snapshotRequest(e.first.Ref().Name)
	held, err := bridge.Snapshot(e.ctx, next.Token, foreign)
	testcheck.NoError(t, err)
	for range 2 {
		testcheck.NoError(t, bridge.SealRealm(e.ctx, original.Token))
	}
	_, err = bridge.Snapshot(e.ctx, original.Token, local)
	testcheck.ErrorIs(t, err, frame.ErrClosed, "sealed Realm kept its original lease")
	if replay, err := bridge.Snapshot(e.ctx, next.Token, foreign); err != nil || !reflect.DeepEqual(replay, held) {
		t.Fatalf("sealing affected another Realm's snapshot: %+v, %v", replay, err)
	}
	_, err = bridge.Snapshot(e.ctx, next.Token, snapshotRequest(e.first.Ref().Name))
	testcheck.ErrorIs(t, err, nil, "sealed Realm retained snapshot capacity")
	_, err = bridge.Snapshot(e.ctx, next.Token, snapshotRequest(e.first.Ref().Name))
	testcheck.ErrorIs(t, err, frame.ErrCapacity, "sealing returned capacity more than once")
}

func TestBridgeConcurrentSnapshotCannotRetainASealedRealmLease(t *testing.T) {
	e, bridge := snapshotBridge(t)
	for iteration := range 16 {
		original, err := bridge.OpenRealm(e.ctx, fmt.Sprintf("realm-%d", iteration), fmt.Sprintf("%032d", iteration))
		testcheck.NoError(t, err)
		start := make(chan struct{})
		results := make(chan error, 8)
		var calls sync.WaitGroup
		for range 8 {
			calls.Go(func() {
				<-start
				_, err := bridge.Snapshot(e.ctx, original.Token, snapshotRequest(e.first.Ref().Name))
				results <- err
			})
		}
		close(start)
		testcheck.NoError(t, bridge.SealRealm(e.ctx, original.Token))
		calls.Wait()
		close(results)
		for err := range results {
			if err != nil && !errors.Is(err, framehost.ErrFenced) && !errors.Is(err, frame.ErrCapacity) {
				t.Fatalf("concurrent snapshot failed outside its admission contract: %v", err)
			}
		}
	}
	next, err := bridge.OpenRealm(e.ctx, "after-race", "abcdef0123456789abcdef0123456789")
	testcheck.NoError(t, err)
	_, err = bridge.Snapshot(e.ctx, next.Token, snapshotRequest(e.first.Ref().Name))
	testcheck.ErrorIs(t, err, nil, "snapshot inserted into a sealed Realm")
}

func TestBridgeSnapshotCloseIsIdempotentAndRealmBound(t *testing.T) {
	e, bridge := snapshotBridge(t)
	first, err := bridge.OpenRealm(e.ctx, "first", "0123456789abcdef0123456789abcdef")
	testcheck.NoError(t, err)
	other, err := bridge.OpenRealm(e.ctx, "other", "abcdef0123456789abcdef0123456789")
	testcheck.NoError(t, err)
	snapshot, err := bridge.Snapshot(e.ctx, first.Token, snapshotRequest(e.first.Ref().Name))
	testcheck.NoError(t, err)
	testcheck.ErrorIs(t, bridge.CloseSnapshot(e.ctx, other.Token, snapshot.ID), framehost.ErrFenced, "another Realm closed snapshot")
	for range 8 {
		testcheck.NoError(t, bridge.CloseSnapshot(e.ctx, first.Token, snapshot.ID))
		snapshot, err = bridge.Snapshot(e.ctx, first.Token, snapshotRequest(e.first.Ref().Name))
		testcheck.ErrorIs(t, err, nil, "abandoned empty selection retained capacity")
	}
	testcheck.NoError(t, bridge.CloseSnapshot(e.ctx, first.Token, snapshot.ID))
	testcheck.NoError(t, bridge.CloseSnapshot(e.ctx, first.Token, snapshot.ID))
	testcheck.NoError(t, bridge.SealRealm(e.ctx, first.Token))
	testcheck.ErrorIs(t, bridge.CloseSnapshot(e.ctx, first.Token, snapshot.ID), nil, "cleanup-only Realm cannot close original snapshot")
}

func TestBridgeSnapshotClosePreservesAcquiredUseAndReplay(t *testing.T) {
	e := openBridge(t, filepath.Join(t.TempDir(), "store.db"), true)
	plan := e.start("snapshot-use")
	request, grant := e.acquire(plan, "original-acquire")
	testcheck.ErrorIs(t, e.bridge.CloseSnapshot(e.ctx, e.credentials.Token, request.OperationID), sqlite.ErrConflict, "snapshot close accepted an acquisition identity")
	reused := request
	reused.OperationID = request.SnapshotID
	_, err := e.bridge.Acquire(e.ctx, e.credentials.Token, reused)
	testcheck.ErrorIs(t, err, sqlite.ErrConflict, "acquisition accepted a snapshot identity")
	_, err = e.bridge.Snapshot(e.ctx, e.credentials.Token, browser.SnapshotRequest{OperationID: request.SnapshotID, Points: []string{e.first.Ref().Name, e.second.Ref().Name}})
	testcheck.ErrorIs(t, err, frame.ErrClosed, "consumed capture was recreated")
	for range 2 {
		testcheck.NoError(t, e.bridge.CloseSnapshot(e.ctx, e.credentials.Token, request.SnapshotID))
	}
	replayed, err := e.bridge.Acquire(e.ctx, e.credentials.Token, request)
	if err != nil || !reflect.DeepEqual(replayed, grant) {
		t.Fatalf("snapshot close replaced original acquisition: %+v %v", replayed, err)
	}
	testcheck.ErrorIs(t, e.bridge.ValidateUse(e.ctx, e.credentials.Token, grant), nil, "snapshot close revoked accepted Use")
	proof := useProof(plan, grant)
	for range 2 {
		ack, err := e.bridge.Prove(e.ctx, e.credentials.Token, proof)
		if err != nil || !ack.Recorded {
			t.Fatalf("original Use release proof: %+v %v", ack, err)
		}
	}
	uses, err := e.store.Uses(e.ctx)
	if err != nil || len(uses) != 1 || !uses[0].Released() {
		t.Fatalf("original Use protection was not released: %+v %v", uses, err)
	}
}

func TestBridgeSnapshotCloseWinsBeforeAcquisition(t *testing.T) {
	e := openBridge(t, filepath.Join(t.TempDir(), "store.db"), true)
	plan := e.start("snapshot-closed")
	request := e.selectionRequest(plan, "closed-acquire")
	testcheck.NoError(t, e.bridge.CloseSnapshot(e.ctx, e.credentials.Token, request.SnapshotID))
	_, err := e.bridge.Acquire(e.ctx, e.credentials.Token, request)
	testcheck.ErrorIs(t, err, framehost.ErrStaleBinding, "closed selection created a Use")
	uses, err := e.store.Uses(e.ctx)
	if err != nil || len(uses) != 0 {
		t.Fatalf("closed selection created durable approval: %+v %v", uses, err)
	}
}

func TestBridgeFailedAcquisitionConsumesSnapshotAndReplaysOriginalRefusal(t *testing.T) {
	e := openBridge(t, filepath.Join(t.TempDir(), "store.db"), true)
	plan := e.start("snapshot-refused")
	request := e.selectionRequest(plan, "refused-acquire")
	request.Selections[0].Candidates = []string{"not-captured"}
	for range 2 {
		_, err := e.bridge.Acquire(e.ctx, e.credentials.Token, request)
		testcheck.ErrorIs(t, err, framehost.ErrStaleBinding, "original refusal was not preserved")
	}
	request.OperationID = "different-acquire"
	request.Selections[0].Candidates = nil
	_, err := e.bridge.Acquire(e.ctx, e.credentials.Token, request)
	testcheck.ErrorIs(t, err, framehost.ErrStaleBinding, "consumed snapshot admitted another operation")
	testcheck.NoError(t, e.bridge.CloseSnapshot(e.ctx, e.credentials.Token, request.SnapshotID))
	_, err = e.bridge.Snapshot(e.ctx, e.credentials.Token, browser.SnapshotRequest{OperationID: request.SnapshotID, Points: []string{e.first.Ref().Name, e.second.Ref().Name}})
	testcheck.ErrorIs(t, err, frame.ErrClosed, "refused acquisition recreated its consumed capture")
}

func TestBridgeSnapshotCloseAndAcquireHaveOneAdmissionWinner(t *testing.T) {
	e := openBridge(t, filepath.Join(t.TempDir(), "store.db"), true)
	plan := e.start("snapshot-race")
	for iteration := range 8 {
		request := e.selectionRequest(plan, fmt.Sprintf("race-acquire-%d", iteration))
		start := make(chan struct{})
		closed := make(chan error, 1)
		go func() { <-start; closed <- e.bridge.CloseSnapshot(e.ctx, e.credentials.Token, request.SnapshotID) }()
		close(start)
		grant, err := e.bridge.Acquire(e.ctx, e.credentials.Token, request)
		testcheck.NoError(t, <-closed)
		if errors.Is(err, framehost.ErrStaleBinding) {
			continue
		}
		testcheck.NoError(t, err)
		replayed, err := e.bridge.Acquire(e.ctx, e.credentials.Token, request)
		if err != nil || !reflect.DeepEqual(replayed, grant) {
			t.Fatal("close raced the accepted operation's receipt")
		}
		_, err = e.bridge.Prove(e.ctx, e.credentials.Token, useProof(plan, grant))
		testcheck.NoError(t, err)
	}
	uses, err := e.store.Uses(e.ctx)
	testcheck.NoError(t, err)
	for _, use := range uses {
		if !use.Released() {
			t.Fatal("snapshot race lost its original release proof")
		}
	}
}

func TestBridgeCleanupOnlyReconnectReleasesSnapshots(t *testing.T) {
	e, bridge := snapshotBridge(t)
	original, err := bridge.OpenRealm(e.ctx, "original", "0123456789abcdef0123456789abcdef")
	testcheck.NoError(t, err)
	for range 2 {
		_, err := bridge.Snapshot(e.ctx, original.Token, snapshotRequest(e.first.Ref().Name))
		testcheck.NoError(t, err)
	}
	authority := original.Authority
	authority.Epoch = "different"
	result, err := bridge.Reconnect(e.ctx, original.Token, browser.ReconnectRequest{Authority: authority, Realm: original.Realm})
	if err != nil || result.Mode != browser.CleanupOnly {
		t.Fatalf("cleanup-only reconnect = %+v, %v", result, err)
	}
	next, err := bridge.OpenRealm(e.ctx, "next", "abcdef0123456789abcdef0123456789")
	testcheck.NoError(t, err)
	_, err = bridge.Snapshot(e.ctx, next.Token, snapshotRequest(e.first.Ref().Name))
	testcheck.ErrorIs(t, err, nil, "cleanup-only Realm retained selection capacity")
}

func TestControlHTTPCloseSnapshotReleasesOnlyTheOriginalLease(t *testing.T) {
	e, bridge := snapshotBridge(t)
	original, err := bridge.OpenRealm(e.ctx, "original", "0123456789abcdef0123456789abcdef")
	testcheck.NoError(t, err)
	snapshot, err := bridge.Snapshot(e.ctx, original.Token, snapshotRequest(e.first.Ref().Name))
	testcheck.NoError(t, err)
	call := func(input any) *httptest.ResponseRecorder {
		encoded, err := json.Marshal(map[string]any{"method": "closeSnapshot", "input": input})
		testcheck.NoError(t, err)
		request := httptest.NewRequest(http.MethodPost, "/control", bytes.NewReader(encoded))
		request.Header.Set("Authorization", "Bearer "+original.Token)
		response := httptest.NewRecorder()
		bridge.Handler().ServeHTTP(response, request)
		return response
	}
	for range 2 {
		if response := call(snapshot.ID); response.Code != http.StatusOK || response.Body.String() != "null" {
			t.Fatalf("close original snapshot = %d %s", response.Code, response.Body.String())
		}
	}
	if response := call(map[string]string{"id": snapshot.ID}); response.Code != http.StatusBadRequest {
		t.Fatalf("unpublished close shape accepted: %d", response.Code)
	}
	for range 2 {
		_, err := bridge.Snapshot(e.ctx, original.Token, snapshotRequest(e.first.Ref().Name))
		testcheck.ErrorIs(t, err, nil, "HTTP close retained snapshot capacity")
	}
}

func TestBridgeRealmSealingRetainsAcquiredUseUntilOriginalProof(t *testing.T) {
	e := openBridge(t, filepath.Join(t.TempDir(), "store.db"), true)
	plan := e.start("snapshot-seal-proof")
	_, grant := e.acquire(plan, "original-acquire")
	pending, err := e.bridge.Snapshot(e.ctx, e.credentials.Token, snapshotRequest(e.first.Ref().Name))
	testcheck.NoError(t, err)
	testcheck.NoError(t, e.bridge.SealRealm(e.ctx, e.credentials.Token))
	testcheck.NoError(t, e.bridge.CloseSnapshot(e.ctx, e.credentials.Token, pending.ID))
	uses, err := e.store.Uses(e.ctx)
	if err != nil || len(uses) != 1 || uses[0].Released() {
		t.Fatalf("Realm sealing replaced the original release proof: %+v %v", uses, err)
	}
	proof := useProof(plan, grant)
	for range 2 {
		ack, err := e.bridge.Prove(e.ctx, e.credentials.Token, proof)
		if err != nil || !ack.Recorded {
			t.Fatalf("sealed Realm lost original Use proof: %+v %v", ack, err)
		}
	}
	uses, err = e.store.Uses(e.ctx)
	if err != nil || len(uses) != 1 || !uses[0].Released() {
		t.Fatalf("original proof did not release the acquired Use: %+v %v", uses, err)
	}
}

type countedMetadata struct{ encodes *atomic.Int32 }

func (m countedMetadata) MarshalJSON() ([]byte, error) {
	if n := m.encodes.Add(1); n != 1 {
		return nil, fmt.Errorf("metadata encoded %d times", n)
	}
	return []byte(`"original"`), nil
}

type snapshotMetadataDriver struct {
	point    framehost.ContractRef
	metadata countedMetadata
}

func (snapshotMetadataDriver) Profile() framehost.Profile { return "snapshot-metadata" }
func (snapshotMetadataDriver) RealmBound() bool           { return true }
func (d snapshotMetadataDriver) Prepare(context.Context, framehost.Setup) ([]framehost.ExportValue, error) {
	return []framehost.ExportValue{{Name: "metadata", Contract: d.point, Metadata: d.metadata, Value: "content"}}, nil
}

func TestSnapshotsReadTheOriginalEncodedPublication(t *testing.T) {
	point, err := framehost.NewPoint[string, string]("test.snapshot-metadata", "1")
	testcheck.NoError(t, err)
	e := openConfiguredBridge(t, filepath.Join(t.TempDir(), "state.sqlite"), true, func(config *browser.BridgeConfig) {
		config.Points = append(config.Points, point.Ref())
		config.MaxPending = 1
	})
	testcheck.NoError(t, e.host.Register(point))
	var encodes atomic.Int32
	driver := snapshotMetadataDriver{point.Ref(), countedMetadata{&encodes}}
	testcheck.NoError(t, e.host.RegisterDriver(driver))
	unit := framehost.UnitDeclaration{
		ID: "metadata", Profile: driver.Profile(),
		Exports: []framehost.ExportDeclaration{{Name: "metadata", Contract: point.Ref()}},
	}
	plugin, err := framehost.Define(framehost.Definition{
		Revision: value.Hash([]byte("snapshot-metadata")), Units: []framehost.Unit{{Declaration: unit}},
	})
	testcheck.NoError(t, err)
	_, err = e.host.Install(e.ctx, framehost.InstallationConfig{ID: "metadata", Plugin: plugin, Enabled: true})
	testcheck.NoError(t, err)
	e.credentials, err = e.bridge.OpenRealm(e.ctx, "open", "0123456789abcdef0123456789abcdef")
	testcheck.NoError(t, err)
	root := framehost.ExportRef{InstallationID: "metadata", Release: plugin.Revision(), UnitID: "metadata", Export: "metadata", Contract: point.Ref()}
	_, err = e.host.ActivateIn(e.ctx, e.credentials.Realm, root)
	testcheck.NoError(t, err)
	for _, id := range []string{"first", "second"} {
		request := snapshotRequest(point.Ref().Name)
		request.OperationID = id
		for range 2 {
			snapshot, err := e.bridge.Snapshot(e.ctx, e.credentials.Token, request)
			if err != nil || len(snapshot.Points) != 1 || len(snapshot.Points[0].Candidates) != 1 || snapshot.Points[0].Candidates[0].MetadataJSON != `"original"` {
				t.Fatalf("snapshot %s: %+v, %v", id, snapshot, err)
			}
		}
		testcheck.NoError(t, e.bridge.CloseSnapshot(e.ctx, e.credentials.Token, id))
	}
	if n := encodes.Load(); n != 1 {
		t.Fatalf("publication encoded %d times", n)
	}
}

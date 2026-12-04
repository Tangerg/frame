package sqlite_test

import (
	"bytes"
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Tangerg/frame/sdk/go"
	"github.com/Tangerg/frame/sdk/go/browser"
	framehost "github.com/Tangerg/frame/sdk/go/host"
	"github.com/Tangerg/frame/sdk/go/sqlite"
)

type receiptModules struct{}

func (receiptModules) Module(context.Context, framehost.UnitBinding) (browser.Artifact, error) {
	return browser.Artifact{}, framehost.ErrUnavailable
}

type receiptBridge struct {
	store       sqlite.Store
	bridge      *browser.Bridge
	credentials browser.Credentials
	point       framehost.ContractRef
}

func openReceiptBridge(t *testing.T) receiptBridge {
	t.Helper()
	admission := framehost.NewAdmission()
	store, err := sqlite.Open(t.Context(), sqlite.Config{Path: filepath.Join(t.TempDir(), "receipt.db"), Admission: admission})
	if err != nil {
		t.Fatal(err)
	}
	host, err := framehost.New(context.Background(), framehost.Config{Authority: store})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if result, err := host.Close(context.Background()); err != nil || !result.Released {
			t.Errorf("Host cleanup: %+v, %v", result, err)
		}
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	point, err := framehost.NewPoint[struct{}, browser.Object]("test.receipt", "1")
	if err != nil {
		t.Fatal(err)
	}
	if err := host.Register(point); err != nil {
		t.Fatal(err)
	}
	bridge, err := browser.NewBridge(t.Context(), browser.BridgeConfig{Host: host, Store: store, Source: receiptModules{}, Points: []framehost.ContractRef{point.Ref()}, MaxPending: 1, MaxRealms: 2})
	if err != nil {
		t.Fatal(err)
	}
	credentials, err := bridge.OpenRealm(t.Context(), "realm", "0123456789abcdef0123456789abcdef")
	if err != nil {
		t.Fatal(err)
	}
	return receiptBridge{store, bridge, credentials, point.Ref()}
}

func TestOpenRealmReplaysItsResidentAfterCommitAcknowledgementLoss(t *testing.T) {
	e := openReceiptBridge(t)
	lost := errors.New("realm registration acknowledgement lost")
	var registered, interrupted atomic.Bool
	sqlite.InstallRealmReceiptFault(t, e.store, nil, func(statement string) error {
		if strings.HasPrefix(statement, "INSERT INTO frame_realms") {
			registered.Store(true)
		}
		if statement == "COMMIT" && registered.Load() && interrupted.CompareAndSwap(false, true) {
			return lost
		}
		return nil
	})
	const operationID = "interrupted-opening"
	const resumeToken = "fedcba9876543210fedcba9876543210"
	if _, err := e.bridge.OpenRealm(t.Context(), operationID, resumeToken); !errors.Is(err, lost) || !errors.Is(err, sqlite.ErrIndeterminate) {
		t.Fatalf("original registration failure was lost: %v", err)
	}
	if _, err := e.bridge.OpenRealm(t.Context(), "other-opening", resumeToken); !errors.Is(err, frame.ErrCapacity) {
		t.Fatalf("unconfirmed opening lost its reserved slot: %v", err)
	}
	if _, err := e.bridge.OpenRealm(t.Context(), operationID, strings.Repeat("x", len(resumeToken))); !errors.Is(err, framehost.ErrFenced) {
		t.Fatalf("another credential settled the original opening: %v", err)
	}
	stored, err := e.store.RealmOperation(t.Context(), operationID)
	if err != nil {
		t.Fatal(err)
	}
	credentials, err := e.bridge.OpenRealm(t.Context(), operationID, resumeToken)
	if err != nil || credentials.Realm != (browser.Realm{ID: stored.ID, Epoch: stored.Epoch}) {
		t.Fatalf("retry lost the original Realm: %+v, %v", credentials.Realm, err)
	}
	if _, err := e.bridge.Snapshot(t.Context(), credentials.Token, browser.SnapshotRequest{OperationID: "live-capture", Points: []string{e.point.Name}}); err != nil {
		t.Fatalf("original Realm could not admit work after replay: %v", err)
	}
	if err := e.bridge.SealRealm(t.Context(), credentials.Token); err != nil {
		t.Fatal(err)
	}
	credentials, err = e.bridge.OpenRealm(t.Context(), operationID, resumeToken)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.bridge.Snapshot(t.Context(), credentials.Token, browser.SnapshotRequest{OperationID: "sealed-capture", Points: []string{e.point.Name}}); !errors.Is(err, framehost.ErrFenced) {
		t.Fatalf("retry reopened the sealed Realm: %v", err)
	}
	if _, err := e.bridge.OpenRealm(t.Context(), "other-opening", resumeToken); err != nil {
		t.Fatalf("sealed Realm retained the original slot: %v", err)
	}
}

func TestOpenRealmReleasesItsSlotAfterConfirmedRollback(t *testing.T) {
	e := openReceiptBridge(t)
	refusal := errors.New("realm registration could not commit")
	var registered, interrupted atomic.Bool
	sqlite.InstallRealmReceiptFault(t, e.store, func(statement string) error {
		if statement == "COMMIT" && registered.Load() && interrupted.CompareAndSwap(false, true) {
			return refusal
		}
		return nil
	}, func(statement string) error {
		if strings.HasPrefix(statement, "INSERT INTO frame_realms") {
			registered.Store(true)
		}
		return nil
	})
	const resumeToken = "fedcba9876543210fedcba9876543210"
	if _, err := e.bridge.OpenRealm(t.Context(), "rolled-back-opening", resumeToken); !errors.Is(err, refusal) || errors.Is(err, sqlite.ErrIndeterminate) {
		t.Fatalf("confirmed rollback was not reported: %v", err)
	}
	if _, err := e.bridge.OpenRealm(t.Context(), "other-opening", resumeToken); err != nil {
		t.Fatalf("confirmed rollback retained the original slot: %v", err)
	}
}

func TestArchivedSnapshotCanBeObservedWithoutTheWriteSlot(t *testing.T) {
	e := openReceiptBridge(t)
	request := browser.SnapshotRequest{OperationID: "original", Points: []string{e.point.Name}}
	original, err := e.bridge.Snapshot(t.Context(), e.credentials.Token, request)
	if err != nil {
		t.Fatal(err)
	}
	writeUnavailable := errors.New("writer slot unavailable")
	sqlite.InstallRealmReceiptFault(t, e.store, func(statement string) error {
		if statement == "BEGIN IMMEDIATE" {
			return writeUnavailable
		}
		return nil
	}, nil)
	observed, err := e.bridge.Snapshot(t.Context(), e.credentials.Token, request)
	if err != nil || observed.ID != original.ID || len(observed.Points) != 1 {
		t.Fatalf("observer needed a writer to read the original capture: %+v %v", observed, err)
	}
	if err := e.bridge.CloseSnapshot(t.Context(), e.credentials.Token, "new-close"); !errors.Is(err, writeUnavailable) {
		t.Fatalf("new receipt did not require the writer: %v", err)
	}
}

func TestSnapshotClosesItsOriginalIdentityAfterReservationCommitFailure(t *testing.T) {
	for _, test := range []struct {
		name            string
		committed       bool
		blockSettlement bool
	}{
		{name: "rollback"},
		{name: "committed", committed: true},
		{name: "unknown settlement", committed: true, blockSettlement: true},
	} {
		for _, closeFirst := range []bool{false, true} {
			name := test.name + "/capture"
			if closeFirst {
				name = test.name + "/close"
			}
			t.Run(name, func(t *testing.T) {
				e := openReceiptBridge(t)
				lost := errors.New("receipt commit acknowledgement lost")
				unavailable := errors.New("receipt settlement unavailable")
				var armed, interrupted, blocked atomic.Bool
				before := func(statement string) error {
					if blocked.Load() && statement == "BEGIN IMMEDIATE" {
						return unavailable
					}
					if !test.committed && statement == "COMMIT" && armed.Load() && interrupted.CompareAndSwap(false, true) {
						return lost
					}
					return nil
				}
				after := func(statement string) error {
					if strings.HasPrefix(statement, "INSERT INTO frame_realm_receipts") {
						armed.Store(true)
					}
					if test.committed && statement == "COMMIT" && armed.Load() && interrupted.CompareAndSwap(false, true) {
						blocked.Store(test.blockSettlement)
						return lost
					}
					return nil
				}
				sqlite.InstallRealmReceiptFault(t, e.store, before, after)
				request := browser.SnapshotRequest{OperationID: "original", Points: []string{e.point.Name}}
				var err error
				if closeFirst {
					err = e.bridge.CloseSnapshot(t.Context(), e.credentials.Token, request.OperationID)
				} else {
					_, err = e.bridge.Snapshot(t.Context(), e.credentials.Token, request)
				}
				if !errors.Is(err, lost) {
					t.Fatalf("original failure was lost: %v", err)
				}
				if test.blockSettlement {
					if err := e.bridge.CloseSnapshot(t.Context(), e.credentials.Token, request.OperationID); !errors.Is(err, unavailable) {
						t.Fatalf("unknown reservation was abandoned: %v", err)
					}
					blocked.Store(false)
				}
				if err := e.bridge.CloseSnapshot(t.Context(), e.credentials.Token, request.OperationID); err != nil {
					t.Fatalf("original snapshot could not close: %v", err)
				}
				receipt, err := e.store.RealmReceipt(t.Context(), request.OperationID)
				if err != nil {
					t.Fatalf("closure has no original receipt: %v", err)
				}
				expected := frame.ErrClosed
				if test.committed && !closeFirst {
					expected = sqlite.ErrIndeterminate
				}
				for range 2 {
					captured, err := e.bridge.Snapshot(t.Context(), e.credentials.Token, request)
					if !errors.Is(err, expected) || captured.ID != "" {
						t.Fatalf("closed original operation recaptured: %+v, %v", captured, err)
					}
					if err := e.bridge.CloseSnapshot(t.Context(), e.credentials.Token, request.OperationID); err != nil {
						t.Fatal(err)
					}
				}
				if repeated, err := e.store.RealmReceipt(t.Context(), request.OperationID); err != nil || !bytes.Equal(repeated, receipt) {
					t.Fatalf("replay rewrote the original receipt: %q, %v", repeated, err)
				}
				fresh := browser.SnapshotRequest{OperationID: "fresh", Points: request.Points}
				if _, err := e.bridge.Snapshot(t.Context(), e.credentials.Token, fresh); err != nil {
					t.Fatalf("settled original operation retained live capacity: %v", err)
				}
				if err := e.bridge.CloseSnapshot(t.Context(), e.credentials.Token, fresh.OperationID); err != nil {
					t.Fatal(err)
				}
			})
		}
	}
}

type snapshotWaitContext struct {
	context.Context
	entered chan struct{}
	once    sync.Once
}

func (c *snapshotWaitContext) Done() <-chan struct{} {
	c.once.Do(func() { close(c.entered) })
	return c.Context.Done()
}

func TestConcurrentSnapshotCloseClaimsARolledBackReservation(t *testing.T) {
	e := openReceiptBridge(t)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	lost := errors.New("receipt commit was refused")
	committing, resume := make(chan struct{}), make(chan struct{})
	var release sync.Once
	defer release.Do(func() { close(resume) })
	var armed, interrupted atomic.Bool
	sqlite.InstallRealmReceiptFault(t, e.store, func(statement string) error {
		if statement == "COMMIT" && armed.Load() && interrupted.CompareAndSwap(false, true) {
			close(committing)
			<-resume
			return lost
		}
		return nil
	}, func(statement string) error {
		if strings.HasPrefix(statement, "INSERT INTO frame_realm_receipts") {
			armed.Store(true)
		}
		return nil
	})
	request := browser.SnapshotRequest{OperationID: "original", Points: []string{e.point.Name}}
	captured := make(chan error, 1)
	go func() {
		_, err := e.bridge.Snapshot(ctx, e.credentials.Token, request)
		captured <- err
	}()
	select {
	case <-committing:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	closing := &snapshotWaitContext{Context: ctx, entered: make(chan struct{})}
	closed := make(chan error, 1)
	go func() { closed <- e.bridge.CloseSnapshot(closing, e.credentials.Token, request.OperationID) }()
	select {
	case <-closing.entered:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	release.Do(func() { close(resume) })
	if err := <-captured; !errors.Is(err, lost) {
		t.Fatalf("capture lost its rollback: %v", err)
	}
	if err := <-closed; err != nil {
		t.Fatalf("joined close could not claim its original identity: %v", err)
	}
	if snapshot, err := e.bridge.Snapshot(ctx, e.credentials.Token, request); !errors.Is(err, frame.ErrClosed) || snapshot.ID != "" {
		t.Fatalf("acknowledged close allowed recapture: %+v, %v", snapshot, err)
	}
}

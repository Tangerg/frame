package browser

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/Tangerg/frame/sdk/go"
	framehost "github.com/Tangerg/frame/sdk/go/host"
	"github.com/Tangerg/frame/sdk/go/sqlite"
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
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	bridge := &Bridge{
		store:      store,
		config:     BridgeConfig{MaxPending: 2},
		operations: make(map[string]*operationSlot),
	}
	const originalID = "original"
	original, _, err := bridge.begin(ctx, originalID, controlRequestIdentity{
		Kind: closeSnapshotOperation, Realm: Realm{ID: "realm", Epoch: "epoch"},
	}, func(*controlOperation) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	if err := bridge.reserveReceipt(ctx, original); err != nil {
		t.Fatal(err)
	}
	// An interrupted archive leaves the original result and its durable reservation.
	original.conclude(nil)
	close(original.done)

	locked, release := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	reading := make(chan error, 1)
	go func() {
		reading <- store.Read(ctx, func(sqlite.Reader) error { close(locked); <-release; return nil })
	}()
	select {
	case <-locked:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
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
	if err := lookup(ctx, "over-capacity"); !errors.Is(err, frame.ErrCapacity) {
		t.Fatalf("third independent control identity: %v", err)
	}
	unblock()
	for _, done := range []<-chan error{reading, retry, independent} {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	if _, err := store.RealmReceipt(ctx, originalID); err != nil {
		t.Fatalf("retry did not archive the original operation: %v", err)
	}
}

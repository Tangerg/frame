package sqlite

import (
	"errors"
	"testing"
)

func TestCallbackConclusionKeepsEveryFailure(t *testing.T) {
	callback, cleanup := errors.New("callback"), errors.New("cleanup")
	if err := concludeCallback(nil, callback, cleanup); !errors.Is(err, callback) || !errors.Is(err, cleanup) {
		t.Fatalf("returned failures were not joined: %v", err)
	}
	conclude := func(recovered any, cleanup error) (panicked any) {
		defer func() { panicked = recover() }()
		_ = concludeCallback(recovered, nil, cleanup)
		return nil
	}
	original := struct{ value string }{"original"}
	if panicked := conclude(original, nil); panicked != original {
		t.Fatalf("callback panic was replaced: %v", panicked)
	}
	panicked, _ := conclude(callback, cleanup).(error)
	if !errors.Is(panicked, callback) || !errors.Is(panicked, cleanup) {
		t.Fatalf("cleanup failure was hidden by the callback panic: %v", panicked)
	}
}

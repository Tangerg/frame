package frame_test

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/Tangerg/frame/sdk/go"
)

// A refusal tells the caller the request did not take effect, so it may only
// be reported when nothing beside it leaves that open.
func TestRefusalIsDefiniteOnlyAlone(t *testing.T) {
	refusal := &frame.Refusal{Code: frame.ConflictCode, Message: "original request differs"}
	if found, ok := frame.RefusalOf(refusal); !ok || found != refusal || !errors.Is(refusal, frame.ErrConflict) {
		t.Fatal("a sole refusal lost its identity or conflict category")
	}
	wrapped := fmt.Errorf("reserve: %w", errors.Join(refusal, nil))
	if found, ok := frame.RefusalOf(wrapped); !ok || found != refusal {
		t.Fatal("context around a sole refusal changed its outcome")
	}
	for _, open := range []error{
		fmt.Errorf("reserve: %w", errors.Join(refusal, errors.New("commit failed"))),
		errors.Join(refusal, &frame.Refusal{Code: "capacity"}),
		errors.Join(refusal, frame.ErrOutcomeUnknown),
		errors.Join(refusal, context.Canceled),
		frame.CallbackPanicError("handler", refusal),
		errors.Join(refusal, frame.ErrCallbackExited),
		&frame.Refusal{Code: "", Message: "no code"},
	} {
		if _, ok := frame.RefusalOf(open); ok {
			t.Fatalf("%v was reported as a definite refusal", open)
		}
	}
	if errors.Is(&frame.Refusal{Code: "invalid_input"}, frame.ErrConflict) {
		t.Fatal("an independent refusal became a command conflict")
	}
}

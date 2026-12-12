package frame_test

import (
	"context"
	"errors"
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
	for _, open := range []error{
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

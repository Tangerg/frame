package distribution

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/Tangerg/frame"
	"github.com/Tangerg/frame/internal/boundedio"
)

func TestBoundedReadReportsCapacityAndPreservesCancellation(t *testing.T) {
	if data, err := readBounded(t.Context(), strings.NewReader("abc"), 2); !errors.Is(err, frame.ErrCapacity) || data != nil {
		t.Fatalf("over-limit input returned %q: %v", data, err)
	}
	ctx, cancel := context.WithCancelCause(t.Context())
	cancel(boundedio.ErrTooLarge)
	data, err := readBounded(ctx, strings.NewReader("abc"), 3)
	if data != nil || !errors.Is(err, context.Canceled) || !errors.Is(err, boundedio.ErrTooLarge) || errors.Is(err, frame.ErrCapacity) {
		t.Fatalf("cancelled input returned %q: %v", data, err)
	}
}

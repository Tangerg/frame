package distribution

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/Tangerg/frame/sdk/go"
)

func TestBoundedReadReportsCapacityAndPreservesCancellation(t *testing.T) {
	if data, err := readBounded(t.Context(), strings.NewReader("abc"), 2); !errors.Is(err, frame.ErrCapacity) || data != nil {
		t.Fatalf("over-limit input returned %q: %v", data, err)
	}
	stopped := errors.New("operator stopped the read")
	ctx, cancel := context.WithCancelCause(t.Context())
	cancel(stopped)
	data, err := readBounded(ctx, strings.NewReader("abc"), 3)
	if data != nil || !errors.Is(err, context.Canceled) || !errors.Is(err, stopped) || errors.Is(err, frame.ErrCapacity) {
		t.Fatalf("cancelled input returned %q: %v", data, err)
	}
}

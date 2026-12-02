package boundedio_test

import (
	"bytes"
	"errors"
	"io"
	"math"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/Tangerg/frame/internal/boundedio"
)

func TestReadAllAdmitsTheFullLimitRange(t *testing.T) {
	for _, limit := range []int64{3, 4, math.MaxInt64} {
		data, err := boundedio.ReadAll(strings.NewReader("abc"), limit)
		if err != nil || string(data) != "abc" {
			t.Fatalf("limit %d changed admitted bytes to %q: %v", limit, data, err)
		}
	}
	for _, limit := range []int64{-1, 0, 2} {
		data, err := boundedio.ReadAll(strings.NewReader("abc"), limit)
		if err != boundedio.ErrTooLarge || data != nil {
			t.Fatalf("limit %d admitted %q: %v", limit, data, err)
		}
	}
	if data, err := boundedio.ReadAll(strings.NewReader(""), 0); err != nil || len(data) != 0 {
		t.Fatalf("empty input exceeded its exact limit: %q, %v", data, err)
	}
}

func TestReadAllPreservesReadAndProbeFailures(t *testing.T) {
	cause := errors.New("source read failed")
	for _, limit := range []int64{3, 4} {
		reader := io.MultiReader(strings.NewReader("abc"), iotest.ErrReader(cause))
		data, err := boundedio.ReadAll(reader, limit)
		if err != cause || data != nil {
			t.Fatalf("limit %d returned %q instead of the failure: %v", limit, data, err)
		}
	}
}

func TestCopyKeepsTheProbeOutOfTheDestination(t *testing.T) {
	var output bytes.Buffer
	input := strings.NewReader("abcde")
	written, err := boundedio.Copy(&output, input, 3)
	if err != boundedio.ErrTooLarge || written != 3 || output.String() != "abc" || input.Len() != 1 {
		t.Fatalf("copy wrote %q (%d bytes) with %d input bytes left: %v", output.String(), written, input.Len(), err)
	}
}

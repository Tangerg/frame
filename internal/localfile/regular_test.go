package localfile_test

import (
	"bytes"
	"errors"
	"math"
	"os"
	"path/filepath"
	"testing"

	"github.com/Tangerg/frame/internal/boundedio"
	"github.com/Tangerg/frame/internal/localfile"
	"github.com/Tangerg/frame/internal/testcheck"
)

func TestReadRegularRefusesOnlyFilesBeyondItsLimit(t *testing.T) {
	path := filepath.Join(t.TempDir(), "input")
	testcheck.NoError(t, os.WriteFile(path, []byte("four"), 0o600))
	for _, limit := range []int64{4, math.MaxInt64} {
		if data, err := localfile.ReadRegular(path, limit); err != nil || !bytes.Equal(data, []byte("four")) {
			t.Fatalf("limit %d changed admitted bytes to %q: %v", limit, data, err)
		}
	}
	if data, err := localfile.ReadRegular(path, 3); !errors.Is(err, boundedio.ErrTooLarge) || data != nil {
		t.Fatalf("file beyond its limit was not refused: %q %v", data, err)
	}
}

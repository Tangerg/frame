package localfile_test

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/Tangerg/frame/internal/localfile"
)

func TestReadRegularRefusesOnlyFilesBeyondItsLimit(t *testing.T) {
	path := filepath.Join(t.TempDir(), "input")
	if err := os.WriteFile(path, []byte("four"), 0o600); err != nil {
		t.Fatal(err)
	}
	if data, err := localfile.ReadRegular(path, 4); err != nil || !bytes.Equal(data, []byte("four")) {
		t.Fatalf("file at its limit was not read whole: %q %v", data, err)
	}
	if data, err := localfile.ReadRegular(path, 3); !errors.Is(err, localfile.ErrTooLarge) || data != nil {
		t.Fatalf("file beyond its limit was not refused: %q %v", data, err)
	}
}

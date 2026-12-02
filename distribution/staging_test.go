package distribution

import (
	"io"
	"os"
	"strings"
	"testing"
)

type stagingRead func([]byte) (int, error)

func (f stagingRead) Read(buffer []byte) (int, error) { return f(buffer) }

func TestStagingWritesEachChunkBeforeReadingTheNext(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	staged := newStagedFiles(root, DefaultLimits())
	const name = "artifact.txt"
	if err := staged.paths.admit(name, fileEntry); err != nil {
		t.Fatal(err)
	}
	reader := io.MultiReader(strings.NewReader("original"), stagingRead(func([]byte) (int, error) {
		data, err := root.ReadFile(name)
		if err != nil || string(data) != "original" {
			t.Fatalf("staging did not write its admitted chunk: %q, %v", data, err)
		}
		return 0, io.EOF
	}))
	if err := staged.writeFile(t.Context(), name, privateFileMode, reader); err != nil {
		t.Fatal(err)
	}
}

package author

import (
	"errors"
	"path/filepath"
	"testing"

	"github.com/Tangerg/frame/sdk/go"
	"github.com/Tangerg/frame/sdk/go/host"
)

func TestFailedAuthorRegistrationLeavesHostAvailableForCorrectedFile(t *testing.T) {
	original, err := host.NewDescriptorContract[string]("author.example", "1", []byte(`{"description":"original"}`))
	if err != nil {
		t.Fatal(err)
	}
	corrected, err := host.NewDescriptorContract[string]("author.example", "1", []byte(`{"description":"corrected"}`))
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), RegistrationsFile)
	h, err := host.New(t.Context(), host.Config{})
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close(t.Context())
	if err := WriteRegistrations(path, original, corrected); err != nil {
		t.Fatal(err)
	}
	if _, err := RegisterContracts(path, h); !errors.Is(err, frame.ErrContractMismatch) {
		t.Fatalf("conflicting author declarations: %v", err)
	}
	if err := WriteRegistrations(path, corrected); err != nil {
		t.Fatal(err)
	}
	if _, err := RegisterContracts(path, h); err != nil {
		t.Fatalf("rejected file retained its first declaration: %v", err)
	}
}

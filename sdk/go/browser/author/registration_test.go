package author

import (
	"errors"
	"path/filepath"
	"testing"

	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/sdk/go"
	"github.com/Tangerg/frame/sdk/go/host"
)

func TestFailedAuthorRegistrationLeavesHostAvailableForCorrectedFile(t *testing.T) {
	original, err := host.NewDescriptorContract[string]("author.example", "1", []byte(`{"description":"original"}`))
	testcheck.NoError(t, err)
	corrected, err := host.NewDescriptorContract[string]("author.example", "1", []byte(`{"description":"corrected"}`))
	testcheck.NoError(t, err)
	path := filepath.Join(t.TempDir(), RegistrationsFile)
	h, err := host.New(t.Context(), host.Config{})
	testcheck.NoError(t, err)
	defer h.Close(t.Context())
	testcheck.NoError(t, WriteRegistrations(path, original, corrected))
	if _, err := RegisterContracts(path, h); !errors.Is(err, frame.ErrContractMismatch) {
		t.Fatalf("conflicting author declarations: %v", err)
	}
	testcheck.NoError(t, WriteRegistrations(path, corrected))
	if _, err := RegisterContracts(path, h); err != nil {
		t.Fatalf("rejected file retained its first declaration: %v", err)
	}
}

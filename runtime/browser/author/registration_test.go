package author

import (
	"path/filepath"
	"testing"

	"github.com/Tangerg/frame/internal/testcheck"
	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/sdk/go"
)

func TestFailedAuthorRegistrationLeavesHostAvailableForCorrectedFile(t *testing.T) {
	original, err := frame.NewDescriptorContract[string]("author.example", "1", []byte(`{"description":"original"}`))
	testcheck.NoError(t, err)
	corrected, err := frame.NewDescriptorContract[string]("author.example", "1", []byte(`{"description":"corrected"}`))
	testcheck.NoError(t, err)
	path := filepath.Join(t.TempDir(), RegistrationsFile)
	h, err := framehost.New(t.Context(), framehost.Config{})
	testcheck.NoError(t, err)
	defer h.Close(t.Context())
	testcheck.NoError(t, WriteRegistrations(path, original, corrected))
	_, err = RegisterContracts(path, h)
	testcheck.ErrorIs(t, err, frame.ErrContractMismatch, "conflicting author declarations")
	testcheck.NoError(t, WriteRegistrations(path, corrected))
	_, err = RegisterContracts(path, h)
	testcheck.ErrorIs(t, err, nil, "rejected file retained its first declaration")
}

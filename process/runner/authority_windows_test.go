package runner

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"
)

func TestWindowsRunnerPinsAuthorityAndRejectsForeignAccess(t *testing.T) {
	parent := t.TempDir()
	directory := filepath.Join(parent, "private")
	original, err := Open(Config{Directory: directory})
	if err != nil {
		t.Fatal(err)
	}
	defer original.Close()
	if competing, err := Open(Config{Directory: directory}); !errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
		if competing != nil {
			_ = competing.Close()
		}
		t.Fatalf("competing authority was not rejected by the original handle: %v", err)
	}
	if err := os.Rename(directory, filepath.Join(parent, "replacement")); err == nil {
		t.Fatal("windows replaced a live authority path")
	}
	if err := original.Close(); err != nil {
		t.Fatal(err)
	}
	descriptor, err := windows.SecurityDescriptorFromString("D:P(A;OICI;FA;;;WD)")
	if err != nil {
		t.Fatal(err)
	}
	acl, _, err := descriptor.DACL()
	if err != nil {
		t.Fatal(err)
	}
	if err := windows.SetNamedSecurityInfo(directory, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, acl, nil); err != nil {
		t.Fatal(err)
	}
	if wrong, err := Open(Config{Directory: directory}); err == nil {
		_ = wrong.Close()
		t.Fatal("runner accepted foreign access to its journal and socket")
	}
}

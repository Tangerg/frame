package distribution

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"testing"

	framehost "github.com/Tangerg/frame/sdk/go/host"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
)

func TestWithdrawalPreservesAnOccupiedRetirementName(t *testing.T) {
	store := storeFixture(t, nil)
	_, _, archive, _ := packageFixture(t)
	release := installArchive(t, store, archive)
	name := retiringDirectoryPrefix + "occupied"
	if err := store.root.Mkdir(name, privateDirectoryMode); err != nil {
		t.Fatal(err)
	}
	original, err := store.root.Lstat(name)
	if err != nil {
		t.Fatal(err)
	}
	err = store.admission.Admit(t.Context(), func(context.Context) error {
		withdrawn, err := store.withdraw(release.Digest, name)
		if withdrawn != nil {
			t.Fatal("refused withdrawal surrendered the original tree")
		}
		return err
	})
	if !errors.Is(err, fs.ErrExist) {
		t.Fatalf("occupied retirement destination: %v", err)
	}
	current, err := store.root.Lstat(name)
	if err != nil || !os.SameFile(original, current) {
		t.Fatalf("retirement destination was replaced: %v", err)
	}
	if _, err := store.Inspect(t.Context(), release.Digest); err != nil {
		t.Fatalf("refused withdrawal changed the immutable release: %v", err)
	}
}

func TestInvalidatedRetentionReadCannotWithdrawRelease(t *testing.T) {
	for _, boundary := range []struct {
		name         string
		cancellation bool
	}{
		{name: "cancellation", cancellation: true},
		{name: "recovery"},
	} {
		t.Run(boundary.name, func(t *testing.T) {
			ctx, cancel := context.WithCancelCause(t.Context())
			defer cancel(nil)
			cause := errors.New("collection invalidated during retention read")
			var invalidate func()
			store := storeFixture(t, func(context.Context, framevalue.Digest) (bool, error) {
				invalidate()
				return false, nil
			})
			expected := framehost.ErrRecoveryRequired
			invalidate = func() { store.admission.RequireRecovery(cause) }
			if boundary.cancellation {
				expected = context.Canceled
				invalidate = func() { cancel(cause) }
			}
			_, _, archive, _ := packageFixture(t)
			release := installArchive(t, store, archive)
			if err := store.Remove(ctx, release.Digest); !errors.Is(err, expected) || !errors.Is(err, cause) {
				t.Errorf("invalidated retention read withdrew a release: %v", err)
			}
			if !boundary.cancellation {
				if err := store.admission.RecoveryError(); !errors.Is(err, cause) {
					t.Errorf("original recovery barrier changed: %v", err)
				}
				if err := store.admission.Recover(t.Context(), func(context.Context) error { return nil }); err != nil {
					t.Fatal(err)
				}
			}
			lease, err := store.Acquire(t.Context(), release.Digest)
			if err != nil {
				t.Fatalf("invalidated collection lost the original release: %v", err)
			}
			defer lease.Close()
			if _, err := lease.Read(t.Context(), "theme.css"); err != nil {
				t.Fatalf("invalidated collection changed original content: %v", err)
			}
			if err := lease.Close(); err != nil {
				t.Fatal(err)
			}
			invalidate = func() {}
			if err := store.Remove(t.Context(), release.Digest); err != nil {
				t.Fatalf("new collection could not withdraw the original release: %v", err)
			}
		})
	}
}

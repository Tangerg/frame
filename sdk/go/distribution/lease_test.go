package distribution

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/sdk/go"
	framehost "github.com/Tangerg/frame/sdk/go/host"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
)

func TestLeaseCopiesShareOneContentClaim(t *testing.T) {
	_, _, archive, _ := packageFixture(t)
	store := storeFixture(t, nil)
	release := installArchive(t, store, archive)
	lease, err := store.Acquire(t.Context(), release.Digest)
	testcheck.NoError(t, err)
	checkCopiedLeaseClaim(t, store, lease)
}

func TestPublishedLeaseCopiesShareOneContentClaim(t *testing.T) {
	for _, cached := range []bool{false, true} {
		name := "new"
		if cached {
			name = "cached"
		}
		t.Run(name, func(t *testing.T) {
			_, _, archive, _ := packageFixture(t)
			store := storeFixture(t, nil)
			if cached {
				installArchive(t, store, archive)
			}
			path := filepath.Join(t.TempDir(), "plugin.zip")
			testcheck.NoError(t, os.WriteFile(path, archive, privateFileMode))
			lease, err := store.ImportArchive(t.Context(), path, new(framevalue.Hash(archive)), nil)
			testcheck.NoError(t, err)
			checkCopiedLeaseClaim(t, store, lease)
		})
	}
}

func checkCopiedLeaseClaim(t *testing.T, store Store, original Lease) {
	t.Helper()
	t.Cleanup(func() { _ = original.Close() })
	release := original.Snapshot()
	independent, err := store.Acquire(t.Context(), release.Digest)
	testcheck.NoError(t, err)
	t.Cleanup(func() { _ = independent.Close() })
	copied := original
	var closers sync.WaitGroup
	for _, lease := range []Lease{original, copied} {
		closers.Go(func() {
			testcheck.Check(t, lease.Close())
		})
	}
	closers.Wait()
	for _, lease := range []Lease{original, copied} {
		_, err := lease.Read(t.Context(), "theme.css")
		testcheck.ErrorIs(t, err, frame.ErrClosed, "closed claim allowed a read")
		_, err = lease.Directory()
		testcheck.ErrorIs(t, err, frame.ErrClosed, "closed claim exposed its directory")
		if lease.Snapshot().Digest != release.Digest {
			t.Error("closing discarded the detached release identity")
		}
	}
	testcheck.ErrorIs(t, store.Remove(t.Context(), release.Digest), framehost.ErrInUse, "copied claim released an independent lease")
	if _, err := independent.Read(t.Context(), "theme.css"); err != nil {
		t.Fatalf("independent lease lost content: %v", err)
	}
	testcheck.NoError(t, independent.Close())
	if err := store.Remove(t.Context(), release.Digest); err != nil {
		t.Fatalf("final claim retained content: %v", err)
	}
	closeStore(t, store)
}

func TestCachedTreeRevalidatesPathsAndCapacity(t *testing.T) {
	for _, mutation := range []struct {
		name   string
		change func(*testing.T, string)
		want   error
	}{
		{name: "writable artifact", want: ErrIntegrity, change: func(t *testing.T, root string) {
			testcheck.NoError(t, os.Chmod(filepath.Join(root, "theme.css"), privateFileMode))
		}},
		{name: "writable metadata", want: ErrIntegrity, change: func(t *testing.T, root string) {
			testcheck.NoError(t, os.Chmod(filepath.Join(root, ManifestName), privateFileMode))
		}},
		{name: "writable directory", want: ErrIntegrity, change: func(t *testing.T, root string) {
			testcheck.NoError(t, os.Mkdir(filepath.Join(root, "assets"), privateDirectoryMode))
		}},
		{name: "unportable directory", want: frame.ErrInvalid, change: func(t *testing.T, root string) {
			testcheck.NoError(t, os.Mkdir(filepath.Join(root, "con"), sealedDirectoryMode))
		}},
		{name: "extra directory capacity", want: frame.ErrCapacity, change: func(t *testing.T, root string) {
			for _, name := range []string{"one", "two"} {
				testcheck.NoError(t, os.Mkdir(filepath.Join(root, name), sealedDirectoryMode))
			}
		}},
		{name: "special file mode", want: frame.ErrInvalid, change: func(t *testing.T, root string) {
			file := filepath.Join(root, "theme.css")
			testcheck.NoError(t, os.Chmod(file, sealedFileMode|fs.ModeSetuid))
			info, err := os.Stat(file)
			if err != nil || info.Mode()&fs.ModeSetuid == 0 {
				t.Fatalf("fixture did not acquire special mode: %v", err)
			}
		}},
	} {
		t.Run(mutation.name, func(t *testing.T) {
			_, _, archive, _ := packageFixture(t)
			store := storeFixture(t, nil)
			store.limits.MaxEntries = 3
			release := installArchive(t, store, archive)
			root := filepath.Join(store.directory, release.Digest.String())
			testcheck.NoError(t, os.Chmod(root, privateDirectoryMode))
			mutation.change(t, root)
			testcheck.NoError(t, os.Chmod(root, sealedDirectoryMode))
			lease, err := store.Acquire(t.Context(), release.Digest)
			if lease.Valid() {
				_ = lease.Close()
			}
			if !errors.Is(err, mutation.want) {
				t.Fatalf("cached tree bypassed import policy: got %v, want %v", err, mutation.want)
			}
		})
	}
}

func TestLeaseReadsRevalidateArtifactExecutability(t *testing.T) {
	for _, test := range []struct {
		name       string
		executable bool
	}{{name: "read"}, {name: "executable", executable: true}} {
		t.Run(test.name, func(t *testing.T) {
			source, manifest, _, _ := packageFixture(t)
			manifest.Artifacts[0].Executable = test.executable
			var archive bytes.Buffer
			_, err := Build(t.Context(), source, manifest, &archive)
			testcheck.NoError(t, err)
			store := storeFixture(t, nil)
			release := installArchive(t, store, archive.Bytes())
			lease, err := store.Acquire(t.Context(), release.Digest)
			testcheck.NoError(t, err)
			defer lease.Close()
			mode := sealedFileMode
			if !test.executable {
				mode |= ownerExecuteBit
			}
			testcheck.NoError(t, os.Chmod(filepath.Join(store.directory, release.Digest.String(), "theme.css"), mode))
			if test.executable {
				_, err = lease.Executable(t.Context(), "theme.css")
			} else {
				_, err = lease.Read(t.Context(), "theme.css")
			}
			testcheck.ErrorIs(t, err, ErrIntegrity, "leased artifact executability drift was accepted")
		})
	}
}

func TestWithdrawalPreservesAnOccupiedRetirementName(t *testing.T) {
	store := storeFixture(t, nil)
	_, _, archive, _ := packageFixture(t)
	release := installArchive(t, store, archive)
	name := retiringDirectoryPrefix + "occupied"
	testcheck.NoError(t, store.root.Mkdir(name, privateDirectoryMode))
	original, err := store.root.Lstat(name)
	testcheck.NoError(t, err)
	err = store.admission.Admit(t.Context(), func(context.Context) error {
		withdrawn, err := store.withdraw(release.Digest, name)
		if withdrawn != nil {
			t.Fatal("refused withdrawal surrendered the original tree")
		}
		return err
	})
	testcheck.ErrorIs(t, err, fs.ErrExist, "occupied retirement destination")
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
				testcheck.ErrorIs(t, store.admission.RecoveryError(), cause, "original recovery barrier changed")
				testcheck.NoError(t, store.admission.Recover(t.Context(), func(context.Context) error { return nil }))
			}
			lease, err := store.Acquire(t.Context(), release.Digest)
			if err != nil {
				t.Fatalf("invalidated collection lost the original release: %v", err)
			}
			defer lease.Close()
			if _, err := lease.Read(t.Context(), "theme.css"); err != nil {
				t.Fatalf("invalidated collection changed original content: %v", err)
			}
			testcheck.NoError(t, lease.Close())
			invalidate = func() {}
			if err := store.Remove(t.Context(), release.Digest); err != nil {
				t.Fatalf("new collection could not withdraw the original release: %v", err)
			}
		})
	}
}

func TestNestedReleaseRetainsItsFinalSealWhenTheStoreReopens(t *testing.T) {
	files := []struct {
		path       string
		content    []byte
		executable bool
	}{
		{path: "assets/theme.css", content: []byte("body { color: blue; }\n")},
		{path: "bin/tools/render", content: []byte("#!/bin/sh\nexit 0\n"), executable: true},
	}
	source := t.TempDir()
	manifest := Manifest{Package: "test.theme", Version: "1.0.0"}
	unit := Unit{ID: "theme", Profile: "static-resource"}
	for _, file := range files {
		path := filepath.Join(source, filepath.FromSlash(file.path))
		testcheck.NoError(t, os.MkdirAll(filepath.Dir(path), privateDirectoryMode))
		artifact := Artifact{Path: file.path, Executable: file.executable}
		testcheck.NoError(t, os.WriteFile(path, file.content, artifact.fileMode(unsealedTree)))
		manifest.Artifacts = append(manifest.Artifacts, artifact)
		unit.Resources = append(unit.Resources, file.path)
	}
	manifest.Units = []Unit{unit}
	var archive bytes.Buffer
	_, err := Build(t.Context(), source, manifest, &archive)
	testcheck.NoError(t, err)
	store := storeFixture(t, nil)
	release := installArchive(t, store, archive.Bytes())
	releasePath := filepath.Join(store.directory, release.Digest.String())
	original, err := os.Stat(releasePath)
	testcheck.NoError(t, err)
	testcheck.NoError(t, store.Close(t.Context()))
	reopened, err := Open(Config{Directory: store.directory, Admission: framehost.NewAdmission(), Trust: store.trust, Retained: store.retained})
	testcheck.NoError(t, err)
	defer reopened.Close(context.Background())
	lease, err := reopened.Acquire(t.Context(), release.Digest)
	testcheck.NoError(t, err)
	defer lease.Close()
	for _, file := range files {
		content, err := lease.Read(t.Context(), file.path)
		if err != nil || !bytes.Equal(content, file.content) {
			t.Fatalf("reopened artifact %s changed: %q, %v", file.path, content, err)
		}
	}
	err = filepath.WalkDir(releasePath, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		mode := sealedFileMode
		if entry.IsDir() {
			mode = sealedDirectoryMode
		} else if path == filepath.Join(releasePath, "bin", "tools", "render") {
			mode |= ownerExecuteBit
		}
		if info.Mode().Perm() != mode {
			t.Errorf("unsealed publication %s: mode=%o, want %o", path, info.Mode().Perm(), mode)
		}
		if path == releasePath && !os.SameFile(original, info) {
			t.Error("reopening replaced the original release directory")
		}
		return nil
	})
	testcheck.NoError(t, err)
}

func TestCachedArtifactDriftRequiresExplicitPublicationRepair(t *testing.T) {
	_, _, archive, _ := packageFixture(t)
	store := storeFixture(t, nil)
	release := installArchive(t, store, archive)
	path := filepath.Join(store.directory, release.Digest.String(), "theme.css")
	testcheck.NoError(t, os.Chmod(path, privateFileMode))
	lease, err := store.Acquire(t.Context(), release.Digest)
	if lease.Valid() {
		_ = lease.Close()
	}
	testcheck.ErrorIs(t, err, ErrIntegrity, "writable cached artifact was admitted")
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != privateFileMode {
		t.Fatalf("acquire changed the cached artifact: %v", err)
	}
	file := filepath.Join(t.TempDir(), "original.zip")
	testcheck.NoError(t, os.WriteFile(file, archive, privateFileMode))
	imported, importErr := store.ImportArchive(t.Context(), file, new(framevalue.Hash(archive)), nil)
	if imported.Valid() {
		defer imported.Close()
	}
	info, statErr := os.Stat(path)
	testcheck.NoError(t, statErr)
	t.Logf("reimport error=%v; final artifact mode=%o", importErr, info.Mode().Perm())
	if importErr != nil || info.Mode().Perm() != sealedFileMode {
		t.Fatal("successful cached import returned a mutable artifact as a sealed release")
	}
}

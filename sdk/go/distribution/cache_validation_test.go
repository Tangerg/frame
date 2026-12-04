package distribution

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/sdk/go"
)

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
			if _, err := Build(t.Context(), source, manifest, &archive); err != nil {
				t.Fatal(err)
			}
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
			if !errors.Is(err, ErrIntegrity) {
				t.Fatalf("leased artifact executability drift was accepted: %v", err)
			}
		})
	}
}

//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd

package distribution

import (
	json "encoding/json/v2"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/sdk/go"
)

func TestReplacedDirectoryCannotBlockReleaseAdmission(t *testing.T) {
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	testcheck.NoError(t, err)
	defer root.Close()
	const name = "staged"
	path := filepath.Join(dir, name)
	testcheck.NoError(t, os.Mkdir(path, 0o700))
	expected, err := root.Stat(name)
	testcheck.NoError(t, err)
	testcheck.NoError(t, os.Rename(path, path+".original"))
	testcheck.NoError(t, syscall.Mkfifo(path, 0o600))

	store := storeAuthority{root: root}
	ctx := t.Context()
	for _, test := range []struct {
		name string
		open func() error
		want error
	}{
		{
			name: "capture",
			open: func() error {
				_, err := Capture(ctx, path, Manifest{}, Limits{})
				return err
			},
			want: syscall.ENOTDIR,
		},
		{
			name: "walk",
			open: func() error {
				_, err := (pathInventory{}).readDirectory(ctx, root, name, expected, DefaultLimits().MaxEntries)
				return err
			},
			want: ErrIntegrity,
		},
		{
			name: "seal",
			open: func() error { return sealEntry(root, name, expected, sealedDirectoryMode) },
			want: ErrIntegrity,
		},
		{
			name: "reopen",
			open: func() error {
				child, err := store.openDirectory(name, expected)
				if child != nil {
					child.Close()
				}
				return err
			},
			want: syscall.ENOTDIR,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			done := make(chan error, 1)
			go func() { done <- test.open() }()
			select {
			case err := <-done:
				testcheck.ErrorIs(t, err, test.want, "replacement directory")
			case <-time.After(2 * time.Second):
				writer, err := os.OpenFile(path, os.O_RDWR|syscall.O_NONBLOCK, 0)
				testcheck.NoError(t, err)
				defer writer.Close()
				t.Fatalf("waited for a FIFO writer: %v", <-done)
			}
		})
	}
}

func TestAnotherDirectoryDoesNotTakeThePlaceOfAnObservedOne(t *testing.T) {
	store := storeFixture(t, nil)
	const name = stagingDirectoryPrefix + "observed"
	path := filepath.Join(store.directory, name)
	testcheck.NoError(t, os.Mkdir(path, privateDirectoryMode))
	observed, err := os.Lstat(path)
	testcheck.NoError(t, err)
	testcheck.NoError(t, os.Chmod(path, sealedDirectoryMode))
	_, err = store.openDirectory(name, observed)
	testcheck.ErrorIs(t, err, ErrIntegrity, "directory with another mode")
	// Linux can give the inode of a removed directory to the next one.
	testcheck.NoError(t, os.Rename(path, path+".moved"))
	testcheck.NoError(t, os.Mkdir(path, privateDirectoryMode))
	_, err = store.openDirectory(name, observed)
	testcheck.ErrorIs(t, err, ErrIntegrity, "another directory")
	testcheck.ErrorIs(t, store.removePrivate(name, observed), ErrIntegrity, "removal of another directory")
	_, err = os.Lstat(path)
	testcheck.NoError(t, err)
}

func TestADirectoryMayInheritItsSetgidBit(t *testing.T) {
	_, _, _, release := packageFixture(t)
	directory := t.TempDir()
	manifest, err := json.Marshal(release.Manifest)
	testcheck.NoError(t, err)
	testcheck.NoError(t, os.WriteFile(filepath.Join(directory, ManifestName), manifest, privateFileMode))
	testcheck.NoError(t, os.WriteFile(filepath.Join(directory, "theme.css"), []byte("body { color: blue; }\n"), privateFileMode))
	nested := filepath.Join(directory, "nested")
	testcheck.NoError(t, os.Mkdir(nested, privateDirectoryMode))
	testcheck.NoError(t, os.Chmod(nested, privateDirectoryMode|fs.ModeSetgid))
	info, err := os.Stat(nested)
	testcheck.NoError(t, err)
	if info.Mode()&fs.ModeSetgid == 0 {
		t.Skip("this file system does not keep the setgid bit")
	}
	root, err := os.OpenRoot(directory)
	testcheck.NoError(t, err)
	defer root.Close()
	_, err = validateTree(t.Context(), root, DefaultLimits(), unsealedTree)
	testcheck.NoError(t, err)
}

func TestCaptureRejectsSymbolicLinksInEveryPathComponent(t *testing.T) {
	dir, manifest, _, _ := packageFixture(t)
	testcheck.NoError(t, os.Symlink("theme.css", filepath.Join(dir, "theme-link.css")))
	testcheck.NoError(t, os.Symlink(".", filepath.Join(dir, "linked")))
	for _, name := range []string{"theme-link.css", "linked/theme.css"} {
		manifest.Artifacts[0].Path = name
		manifest.Units[0].Resources[0] = name
		_, err := Capture(t.Context(), dir, manifest, Limits{})
		testcheck.ErrorIs(t, err, frame.ErrInvalid, name)
	}
}

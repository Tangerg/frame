package distribution

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
)

func TestBoundedArchiveDirectory(t *testing.T) {
	var data bytes.Buffer
	writer := zip.NewWriter(&data)
	for _, name := range []string{"one", "two", "three"} {
		_, err := writer.Create(name)
		testcheck.NoError(t, err)
	}
	testcheck.NoError(t, writer.Close())
	limits := DefaultLimits()
	limits.MaxEntries = 2
	if _, err := limits.openArchive(data.Bytes()); !errors.Is(err, frame.ErrCapacity) {
		t.Fatal(err)
	}
	const endBytes = 22
	end := data.Bytes()[data.Len()-endBytes:]
	binary.LittleEndian.PutUint16(end[8:], 1)
	binary.LittleEndian.PutUint16(end[10:], 1)
	if _, err := limits.openArchive(data.Bytes()); !errors.Is(err, errDamagedDirectory) {
		t.Fatal(err)
	}
	binary.LittleEndian.PutUint16(end[8:], 0xffff)
	binary.LittleEndian.PutUint16(end[10:], 0xffff)
	if _, err := limits.openArchive(data.Bytes()); !errors.Is(err, frame.ErrInvalid) {
		t.Fatal(err)
	}
}

func TestCompressionRatioIncludesRemainder(t *testing.T) {
	limits := DefaultLimits()
	limits.MaxCompressionRatio = 2
	for _, item := range []struct {
		expanded, compressed uint64
		allowed              bool
	}{
		{expanded: 199, compressed: 100, allowed: true},
		{expanded: 200, compressed: 100, allowed: true},
		{expanded: 201, compressed: 100, allowed: false},
		{expanded: 0, compressed: 0, allowed: true},
		{expanded: 1, compressed: 0, allowed: false},
	} {
		if got := limits.admitsCompressionRatio(item.expanded, item.compressed); got != item.allowed {
			t.Fatalf("%d/%d: admitted %t", item.expanded, item.compressed, got)
		}
	}
}

func TestBuildRejectsReservedNamespaceBeforePublication(t *testing.T) {
	for _, name := range []string{"MANIFEST.JSON", "Manifest.Json", "manifest.json/entry"} {
		dir := t.TempDir()
		path := filepath.Join(dir, filepath.FromSlash(name))
		testcheck.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
		testcheck.NoError(t, os.WriteFile(path, []byte("artifact"), 0o600))
		manifest := Manifest{Package: "demo", Version: "1", Artifacts: []Artifact{{Path: name}}}
		var out bytes.Buffer
		if _, err := Build(t.Context(), dir, manifest, &out); !errors.Is(err, frame.ErrInvalid) || out.Len() != 0 {
			t.Fatalf("%q: %v, %d bytes", name, err, out.Len())
		}
	}
}

func TestCaptureTellsALimitFromAMissingFile(t *testing.T) {
	source, manifest, _, _ := packageFixture(t)
	_, err := Capture(t.Context(), source, manifest, Limits{MaxExpandedBytes: 1})
	if !errors.Is(err, frame.ErrCapacity) || errors.Is(err, ErrIntegrity) {
		t.Fatalf("source beyond the limit: %v", err)
	}
	testcheck.NoError(t, os.Remove(filepath.Join(source, "theme.css")))
	_, err = Capture(t.Context(), source, manifest, Limits{})
	if !errors.Is(err, fs.ErrNotExist) || errors.Is(err, ErrIntegrity) {
		t.Fatalf("source without a listed file: %v", err)
	}
}

func TestReimportFinishesInterruptedSeal(t *testing.T) {
	_, _, archive, _ := packageFixture(t)
	store := storeFixture(t, nil)
	release := installArchive(t, store, archive)
	tree := filepath.Join(store.directory, release.Digest.String())
	testcheck.NoError(t, os.Chmod(tree, 0o700))
	restored := installArchive(t, store, archive)
	testcheck.Equal(t, restored.Digest, release.Digest, "release changed on reimport")
	_, err := store.Inspect(t.Context(), release.Digest)
	testcheck.NoError(t, err)
}

func archiveSeed(f *testing.F, names ...string) []byte {
	f.Helper()
	var data bytes.Buffer
	writer := zip.NewWriter(&data)
	for _, name := range names {
		entry, err := writer.Create(name)
		if err != nil {
			f.Fatal(err)
		}
		if _, err = entry.Write([]byte(name)); err != nil {
			f.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		f.Fatal(err)
	}
	return data.Bytes()
}

func FuzzOpenArchiveRefusesWithAClass(f *testing.F) {
	limits := DefaultLimits()
	limits.MaxEntries = 4
	for _, archive := range [][]byte{
		archiveSeed(f),
		archiveSeed(f, "manifest.json"),
		archiveSeed(f, "manifest.json", "unit/index.js", "unit/README.md"),
		archiveSeed(f, "a", "b", "c", "d", "e"),
	} {
		f.Add(archive)
		f.Add(archive[:len(archive)-1])
		f.Add(archive[len(archive)/2:])
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		reader, err := limits.openArchive(data)
		if err != nil {
			if !errors.Is(err, frame.ErrInvalid) && !errors.Is(err, frame.ErrCapacity) {
				t.Fatalf("unclassified archive refusal: %v", err)
			}
			return
		}
		if len(reader.File) > limits.MaxEntries {
			t.Fatalf("admitted %d entries under a limit of %d", len(reader.File), limits.MaxEntries)
		}
	})
}

type stagingRead func([]byte) (int, error)

func (f stagingRead) Read(buffer []byte) (int, error) { return f(buffer) }

func TestStagingWritesEachChunkBeforeReadingTheNext(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	testcheck.NoError(t, err)
	defer root.Close()
	staged := &staging{root: root}
	const name, content = "artifact.txt", "original"
	info := (&zip.FileHeader{Name: name, UncompressedSize64: uint64(len(content))}).FileInfo()
	reader := io.MultiReader(strings.NewReader(content), stagingRead(func([]byte) (int, error) {
		data, err := root.ReadFile(name)
		if err != nil || string(data) != content {
			t.Fatalf("staging did not write its admitted chunk: %q, %v", data, err)
		}
		return 0, io.EOF
	}))
	testcheck.NoError(t, staged.writeFile(t.Context(), name, info, reader))
	err = staged.writeFile(t.Context(), "larger.txt", info, strings.NewReader(content+" and more"))
	testcheck.ErrorIs(t, err, frame.ErrCapacity, "staging beyond the size that was admitted")
}

func TestBoundedReadReportsCapacityAndPreservesCancellation(t *testing.T) {
	if data, err := readBounded(t.Context(), strings.NewReader("abc"), 3, 2); !errors.Is(err, frame.ErrCapacity) || data != nil {
		t.Fatalf("over-limit input returned %q: %v", data, err)
	}
	stopped := errors.New("operator stopped the read")
	ctx, cancel := context.WithCancelCause(t.Context())
	cancel(stopped)
	data, err := readBounded(ctx, strings.NewReader("abc"), 3, 3)
	if data != nil || !errors.Is(err, context.Canceled) || !errors.Is(err, stopped) || errors.Is(err, frame.ErrCapacity) {
		t.Fatalf("cancelled input returned %q: %v", data, err)
	}
}

type countedDirectory struct {
	fs.ReadDirFile
	requests []int
	entries  int
}

func (d *countedDirectory) ReadDir(n int) ([]fs.DirEntry, error) {
	d.requests = append(d.requests, n)
	entries, err := d.ReadDirFile.ReadDir(n)
	d.entries += len(entries)
	return entries, err
}

func TestDirectoryEnumerationUsesTheOriginalEntryBudget(t *testing.T) {
	source := t.TempDir()
	for index := range directoryReadBatch + 2 {
		testcheck.NoError(t, os.WriteFile(filepath.Join(source, fmt.Sprintf("entry-%04d", index)), nil, privateFileMode))
	}
	root, err := os.OpenRoot(source)
	testcheck.NoError(t, err)
	defer root.Close()
	for _, limit := range []int{1, 2, directoryReadBatch - 1, directoryReadBatch + 1} {
		t.Run(fmt.Sprint(limit), func(t *testing.T) {
			file, err := root.Open(".")
			testcheck.NoError(t, err)
			defer file.Close()
			directory := &countedDirectory{ReadDirFile: file}
			paths := reservedMetadataPaths()
			_, err = paths.readEntries(t.Context(), directory, ".", len(paths)+limit)
			testcheck.ErrorIs(t, err, frame.ErrCapacity, "oversized directory was admitted")
			if directory.entries != limit+1 {
				t.Fatalf("allocated %d entries for %d available slots and one excess probe", directory.entries, limit)
			}
			for _, requested := range directory.requests {
				if requested < 1 || requested > min(directoryReadBatch, limit) {
					t.Fatalf("unbounded directory read: %v", directory.requests)
				}
			}
		})
	}
}

func TestDirectoryWalkCountsEveryDirectoryAndFileOnce(t *testing.T) {
	source := t.TempDir()
	for _, name := range []string{"branch/inner/file", "branch/sibling", "leaf"} {
		filename := filepath.Join(source, name)
		testcheck.NoError(t, os.MkdirAll(filepath.Dir(filename), privateDirectoryMode))
		testcheck.NoError(t, os.WriteFile(filename, nil, privateFileMode))
	}
	root, err := os.OpenRoot(source)
	testcheck.NoError(t, err)
	defer root.Close()
	expected := []string{"branch", "branch/inner", "branch/inner/file", "branch/sibling", "leaf"}
	for _, limit := range []int{len(expected) - 1, len(expected)} {
		paths := pathInventory{}
		var visited []string
		err := paths.walk(t.Context(), root, limit, func(name string, _ fs.DirEntry) error {
			visited = append(visited, name)
			return nil
		})
		if limit < len(expected) {
			testcheck.ErrorIs(t, err, frame.ErrCapacity, "nested directory bypassed shared capacity")
			continue
		}
		if err != nil || !reflect.DeepEqual(visited, expected) || len(paths) != len(expected) {
			t.Fatalf("admitted tree changed: paths=%v visited=%v error=%v", paths, visited, err)
		}
	}
}

func TestDirectoryWalkRefusesReplacementBeforeDescending(t *testing.T) {
	source := t.TempDir()
	nested := filepath.Join(source, "nested")
	testcheck.NoError(t, os.Mkdir(nested, privateDirectoryMode))
	root, err := os.OpenRoot(source)
	testcheck.NoError(t, err)
	defer root.Close()
	paths := pathInventory{}
	err = paths.walk(t.Context(), root, DefaultLimits().MaxEntries, func(name string, _ fs.DirEntry) error {
		testcheck.Equal(t, name, "nested", "replacement entered the original inventory")
		if err := os.Rename(nested, filepath.Join(source, "original")); err != nil {
			return err
		}
		return os.Mkdir(nested, privateDirectoryMode)
	})
	testcheck.ErrorIs(t, err, ErrIntegrity, "replacement directory was followed")
}

func TestExecutableInventoryOwnsPublishedPermissions(t *testing.T) {
	for _, test := range []struct {
		executable bool
		mode       fs.FileMode
	}{
		{false, 0},
		{false, 0o001},
		{true, 0},
		{true, 0o010},
		{true, 0o100},
	} {
		executable, mode := test.executable, test.mode
		t.Run(fmt.Sprintf("executable=%t/mode=%03o", executable, mode), func(t *testing.T) {
			source, manifest, _, _ := packageFixture(t)
			testcheck.NoError(t, os.WriteFile(filepath.Join(source, "theme.css"), []byte("#!/bin/sh\nexit 0\n"), privateFileMode))
			manifest.Artifacts[0].Executable = executable
			var built bytes.Buffer
			_, err := Build(t.Context(), source, manifest, &built)
			testcheck.NoError(t, err)
			reader, err := zip.NewReader(bytes.NewReader(built.Bytes()), int64(built.Len()))
			testcheck.NoError(t, err)
			var changed bytes.Buffer
			writer := zip.NewWriter(&changed)
			for _, entry := range reader.File {
				header := entry.FileHeader
				if header.Name == "theme.css" {
					header.SetMode(mode)
				}
				output, err := writer.CreateHeader(&header)
				testcheck.NoError(t, err)
				input, err := entry.Open()
				testcheck.NoError(t, err)
				_, copyErr := io.Copy(output, input)
				testcheck.NoError(t, errors.Join(copyErr, input.Close()))
			}
			testcheck.NoError(t, writer.Close())
			store := storeFixture(t, nil)
			archive := filepath.Join(t.TempDir(), "release.zip")
			testcheck.NoError(t, os.WriteFile(archive, changed.Bytes(), privateFileMode))
			digest := framevalue.Hash(changed.Bytes())
			verified, verifyErr := VerifyArchive(t.Context(), archive, &digest, DefaultLimits())
			lease, err := store.ImportArchive(t.Context(), archive, &digest, nil)
			if (mode&fileExecuteMask != 0) != executable {
				if !errors.Is(verifyErr, ErrIntegrity) || !errors.Is(err, ErrIntegrity) {
					t.Fatalf("mismatched executable declaration: verification %v, import %v", verifyErr, err)
				}
				return
			}
			testcheck.NoError(t, err)
			defer lease.Close()
			release := lease.Snapshot()
			if verifyErr != nil || verified.Release.Digest != release.Digest {
				t.Fatalf("verification and import disagree on the release: %+v, %v", verified, verifyErr)
			}
			path := filepath.Join(store.directory, release.Digest.String(), "theme.css")
			info, err := os.Stat(path)
			testcheck.NoError(t, err)
			publishedMode := sealedFileMode
			if executable {
				publishedMode |= ownerExecuteBit
			}
			if info.Mode().Perm() != publishedMode {
				t.Fatalf("published mode=%o", info.Mode().Perm())
			}
			path, err = lease.Executable(t.Context(), "theme.css")
			if !executable {
				testcheck.ErrorIs(t, err, frame.ErrInvalid, "non-executable exposed")
				return
			}
			testcheck.NoError(t, err)
			testcheck.ErrorIs(t, exec.CommandContext(t.Context(), path).Run(), nil, "verified executable could not execute")
		})
	}
}

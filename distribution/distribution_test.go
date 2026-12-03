package distribution

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/Tangerg/frame"
	framehost "github.com/Tangerg/frame/host"
	framevalue "github.com/Tangerg/frame/value"
)

func TestCachedArchiveStillRequiresItsApprovedPublisher(t *testing.T) {
	ctx := t.Context()
	_, _, files, _ := packageFixture(t)
	archive := filepath.Join(t.TempDir(), "signed.zip")
	if err := os.WriteFile(archive, files, 0600); err != nil {
		t.Fatal(err)
	}
	digest := framevalue.Hash(files)
	publisher, signer, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signature, err := SignArchiveDigest(digest, signer)
	if err != nil {
		t.Fatal(err)
	}
	store := storeFixture(t, nil)
	store.trust = func(_ context.Context, origin Source, _ Release) error {
		return VerifyArchiveSignature(origin.ArchiveDigest, publisher, signature)
	}
	original, err := store.ImportArchive(ctx, archive, new(digest), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer original.Close()
	host, err := framehost.New(ctx, framehost.Config{Authority: store.admission})
	if err != nil {
		t.Fatal(err)
	}
	defer host.Close(ctx)
	driver, err := NewResourceDriver(store)
	if err != nil {
		t.Fatal(err)
	}
	if err := host.RegisterDriver(driver); err != nil {
		t.Fatal(err)
	}
	cached, err := store.Acquire(ctx, original.Snapshot().Digest)
	if err != nil {
		t.Fatal(err)
	}
	defer cached.Close()
	config := Installation{ID: "signed-theme", Enabled: true}
	if _, err := cached.Install(ctx, host, config); !errors.Is(err, ErrUntrusted) {
		t.Fatalf("a content claim invented publisher approval: %v", err)
	}
	publisher, _, err = ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.ImportArchive(ctx, archive, new(digest), nil); !errors.Is(err, ErrUntrusted) {
		t.Fatalf("cached release bypassed the current publisher decision: %v", err)
	}
	if _, err := original.Install(ctx, host, config); !errors.Is(err, ErrUntrusted) {
		t.Fatalf("a previously approved lease bypassed the current publisher decision: %v", err)
	}
	if _, err := original.Read(ctx, "theme.css"); err != nil {
		t.Fatalf("policy rotation revoked an existing content lease: %v", err)
	}
}

func packageFixture(t *testing.T) (string, Manifest, []byte, Release) {
	t.Helper()
	directory := t.TempDir()
	if err := os.WriteFile(filepath.Join(directory, "theme.css"), []byte("body { color: blue; }\n"), 0600); err != nil {
		t.Fatal(err)
	}
	manifest := Manifest{Package: "test.theme", Version: "1.0.0", Artifacts: []Artifact{{Path: "theme.css"}}, Units: []Unit{{ID: "theme", Profile: "static-resource", Resources: []string{"theme.css"}}}}
	var archive bytes.Buffer
	release, err := Build(context.Background(), directory, manifest, &archive)
	if err != nil {
		t.Fatal(err)
	}
	return directory, manifest, archive.Bytes(), release
}

func storeFixture(t testing.TB, retained func(context.Context, framevalue.Digest) (bool, error)) Store {
	t.Helper()
	if retained == nil {
		retained = func(context.Context, framevalue.Digest) (bool, error) { return false, nil }
	}
	store, err := Open(Config{Directory: t.TempDir(), Admission: framehost.NewAdmission(), Trust: func(context.Context, Source, Release) error { return nil }, Retained: retained})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := store.Close(ctx); err != nil {
			t.Error(err)
		}
		if err := removeSealed(store.directory); err != nil {
			t.Error(err)
		}
	})
	return store
}

func installArchive(t *testing.T, store Store, data []byte) Release {
	t.Helper()
	lease := importArchive(t, store, data)
	release := lease.Snapshot()
	if err := lease.Close(); err != nil {
		t.Fatal(err)
	}
	return release
}

func importArchive(t *testing.T, store Store, data []byte) Lease {
	t.Helper()
	file := filepath.Join(t.TempDir(), "plugin.zip")
	if err := os.WriteFile(file, data, 0600); err != nil {
		t.Fatal(err)
	}
	lease, err := store.ImportArchive(context.Background(), file, new(framevalue.Hash(data)), nil)
	if err != nil {
		t.Fatal(err)
	}
	return lease
}

func TestBuildDeterministicAndResourceNeedsNoMethods(t *testing.T) {
	directory, manifest, archive, built := packageFixture(t)
	var second bytes.Buffer
	other, err := Build(context.Background(), directory, manifest, &second)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(archive, second.Bytes()) || built.Digest != other.Digest {
		t.Fatal("same release produced different bytes")
	}
	store := storeFixture(t, nil)
	release := installArchive(t, store, archive)
	if !reflect.DeepEqual(release, built) || len(release.Manifest.Units[0].Exports) != 0 {
		t.Fatal("resource release changed its declaration")
	}
	lease, err := store.Acquire(context.Background(), release.Digest)
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Close()
	data, err := lease.Read(context.Background(), "theme.css")
	if err != nil || string(data) != "body { color: blue; }\n" {
		t.Fatalf("resource: %q %v", data, err)
	}
}

func TestBuildReturnsTheDetachedManifestItArchived(t *testing.T) {
	directory, manifest, _, _ := packageFixture(t)
	manifest.Contracts = []framehost.ContractRef{}
	manifest.Units[0].Exports = []framehost.ExportDeclaration{}
	var out bytes.Buffer
	built, err := Build(t.Context(), directory, manifest, &out)
	if err != nil {
		t.Fatal(err)
	}
	store := storeFixture(t, nil)
	verified := installArchive(t, store, out.Bytes())
	if !reflect.DeepEqual(built, verified) {
		t.Error("build and archive validation projected different manifests for the same release")
	}
	manifest.Units[0].Resources[0] = "edited.css"
	if built.Manifest.Units[0].Resources[0] != "theme.css" {
		t.Fatal("the author manifest can change the published release")
	}
}

func TestRepeatedImportUsesOneCanonicalRelease(t *testing.T) {
	source, _, archive, _ := packageFixture(t)
	store := storeFixture(t, nil)
	first := installArchive(t, store, archive)
	data, err := json.Marshal(first.Manifest)
	if err != nil {
		t.Fatal(err)
	}
	var input map[string]json.RawMessage
	if err := json.Unmarshal(data, &input); err != nil {
		t.Fatal(err)
	}
	input["contracts"] = json.RawMessage(`[]`)
	data, err = json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, ManifestName), data, 0600); err != nil {
		t.Fatal(err)
	}
	var trusted Release
	checks := 0
	store.trust = func(_ context.Context, _ Source, release Release) error {
		checks++
		trusted = release
		return nil
	}
	lease, err := store.ImportDirectory(t.Context(), source, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Close()
	inspected, err := store.Inspect(t.Context(), first.Digest)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(lease.Snapshot(), inspected) {
		t.Error("import and inspection disagree about the canonical release")
	}
	if !reflect.DeepEqual(trusted, inspected) {
		t.Error("publisher policy assessed a different release from inspection")
	}
	if checks != 1 {
		t.Errorf("one import required %d publisher decisions", checks)
	}
	again, err := store.Acquire(t.Context(), first.Digest)
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	if !reflect.DeepEqual(again.Snapshot(), lease.Snapshot()) {
		t.Error("reacquiring the release changed its snapshot")
	}
	refusal := errors.New("cached projection refused")
	store.trust = func(_ context.Context, _ Source, release Release) error {
		if release.Digest == first.Digest {
			return refusal
		}
		return nil
	}
	if _, err := store.ImportDirectory(t.Context(), source, nil); !errors.Is(err, ErrUntrusted) || !errors.Is(err, refusal) {
		t.Fatalf("duplicate install bypassed final cache trust: %v", err)
	}
	if err := errors.Join(lease.Close(), again.Close()); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(store.directory, first.Digest.String()), 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := store.ImportDirectory(t.Context(), source, nil); !errors.Is(err, ErrUntrusted) {
		t.Fatal(err)
	}
	if _, err := store.Inspect(t.Context(), first.Digest); !errors.Is(err, ErrIntegrity) {
		t.Fatalf("rejected recovery exposed cached tree: %v", err)
	}
	if err := store.Remove(t.Context(), first.Digest); err != nil {
		t.Fatalf("refused cached projection retained a leaked lease: %v", err)
	}
}

func TestManifestDependencyChangesCreateDistinctImmutableReleases(t *testing.T) {
	source, manifest, _, _ := packageFixture(t)
	store := storeFixture(t, nil)
	var releases []Release
	for _, name := range []string{"first", "second"} {
		manifest.Dependencies = []Dependency{{Package: "dependency", Release: framevalue.Hash([]byte(name))}}
		var archive bytes.Buffer
		built, err := Build(t.Context(), source, manifest, &archive)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(built.Manifest.Dependencies, manifest.Dependencies) {
			t.Fatal("release does not keep its manifest dependencies")
		}
		releases = append(releases, installArchive(t, store, archive.Bytes()))
	}
	if releases[0].Digest == releases[1].Digest {
		t.Fatal("changed dependency retained the same release identity")
	}
	for _, release := range releases {
		inspected, err := store.Inspect(t.Context(), release.Digest)
		if err != nil || !reflect.DeepEqual(release, inspected) {
			t.Fatalf("release changed in cache: %+v, %v", inspected, err)
		}
	}
	for _, invalid := range [][]Dependency{
		{{Package: "invalid package", Release: framevalue.Hash([]byte("valid"))}},
		{{Package: "dependency", Release: framevalue.Digest{}}},
		{manifest.Dependencies[0], manifest.Dependencies[0]},
	} {
		manifest.Dependencies = invalid
		if _, err := manifest.Identity(); !errors.Is(err, frame.ErrInvalid) {
			t.Fatalf("invalid canonical dependencies admitted: %+v, %v", invalid, err)
		}
	}
}

func TestArchivePathsAliasesAndSymlinksAreRefusedBeforeTrust(t *testing.T) {
	_, _, valid, _ := packageFixture(t)
	for _, name := range []string{"../escape", "/absolute", "a\\b", "A/theme.css", "con.txt"} {
		t.Run(name, func(t *testing.T) {
			store := storeFixture(t, nil)
			data := rewriteArchive(t, valid, func(writer *zip.Writer) {
				file, err := writer.Create(name)
				if err != nil {
					t.Fatal(err)
				}
				_, _ = file.Write([]byte("bad"))
			})
			file := filepath.Join(t.TempDir(), "bad.zip")
			_ = os.WriteFile(file, data, 0600)
			if _, err := VerifyArchive(t.Context(), file, nil, DefaultLimits()); err == nil {
				t.Fatal("unsafe or undeclared archive passed verification")
			}
			if _, err := store.ImportArchive(context.Background(), file, new(framevalue.Hash(data)), nil); err == nil {
				t.Fatal("unsafe or undeclared archive was accepted")
			}
		})
	}
	store := storeFixture(t, nil)
	data := rewriteArchive(t, valid, func(writer *zip.Writer) {
		header := &zip.FileHeader{Name: "link"}
		header.SetMode(os.ModeSymlink | 0777)
		file, err := writer.CreateHeader(header)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = file.Write([]byte("/tmp/outside"))
	})
	file := filepath.Join(t.TempDir(), "symlink.zip")
	_ = os.WriteFile(file, data, 0600)
	if _, err := VerifyArchive(t.Context(), file, nil, DefaultLimits()); !errors.Is(err, frame.ErrInvalid) {
		t.Fatalf("symlink archive verification: %v", err)
	}
	if _, err := store.ImportArchive(context.Background(), file, new(framevalue.Hash(data)), nil); err == nil {
		t.Fatal("symlink archive accepted")
	}
}

func TestArchiveDigestLimitsAndTrust(t *testing.T) {
	_, _, data, _ := packageFixture(t)
	store := storeFixture(t, nil)
	file := filepath.Join(t.TempDir(), "plugin.zip")
	_ = os.WriteFile(file, data, 0600)
	if _, err := store.ImportArchive(context.Background(), file, new(framevalue.Hash([]byte("different"))), nil); !errors.Is(err, ErrIntegrity) {
		t.Fatalf("digest: %v", err)
	}
	reader, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	var expanded int64
	for _, entry := range reader.File {
		expanded += int64(entry.UncompressedSize64)
	}
	store.limits.MaxExpandedBytes = expanded
	if _, err := VerifyArchive(t.Context(), file, nil, store.limits); err != nil {
		t.Fatalf("exact expanded size: %v", err)
	}
	store.limits.MaxExpandedBytes--
	if _, err := VerifyArchive(t.Context(), file, nil, store.limits); !errors.Is(err, frame.ErrCapacity) {
		t.Fatalf("expanded size verification: %v", err)
	}
	if _, err := store.ImportArchive(context.Background(), file, new(framevalue.Hash(data)), nil); !errors.Is(err, frame.ErrCapacity) {
		t.Fatalf("size: %v", err)
	}
	store.limits = DefaultLimits()
	store.trust = func(context.Context, Source, Release) error { return errors.New("publisher is not approved") }
	if _, err := store.ImportArchive(context.Background(), file, new(framevalue.Hash(data)), nil); !errors.Is(err, ErrUntrusted) {
		t.Fatalf("trust: %v", err)
	}
	entries, err := os.ReadDir(store.directory)
	if err != nil || len(entries) != 0 {
		t.Fatalf("rejected staging remained: %v %v", entries, err)
	}
}

func TestDirectorySnapshotCannotFollowLaterSourceChanges(t *testing.T) {
	_, _, data, _ := packageFixture(t)
	root := t.TempDir()
	archive, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range archive.File {
		reader, err := entry.Open()
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(reader)
		_ = reader.Close()
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, entry.Name), body, 0600); err != nil {
			t.Fatal(err)
		}
	}
	store := storeFixture(t, nil)
	lease, err := store.ImportDirectory(context.Background(), root, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Close()
	if err := os.WriteFile(filepath.Join(root, "theme.css"), []byte("changed source"), 0600); err != nil {
		t.Fatal(err)
	}
	actual, err := lease.Read(context.Background(), "theme.css")
	if err != nil || string(actual) != "body { color: blue; }\n" {
		t.Fatalf("source replaced release: %q %v", actual, err)
	}
	if _, err := store.ImportDirectory(context.Background(), root, nil); !errors.Is(err, ErrIntegrity) {
		t.Fatalf("drift source accepted: %v", err)
	}
}

func TestReadAndDurableProtectionPreventCollection(t *testing.T) {
	_, _, data, _ := packageFixture(t)
	retained := true
	store := storeFixture(t, func(context.Context, framevalue.Digest) (bool, error) { return retained, nil })
	release := installArchive(t, store, data)
	lease, err := store.Acquire(context.Background(), release.Digest)
	if err != nil {
		t.Fatal(err)
	}
	retained = false
	if err := store.Remove(context.Background(), release.Digest); !errors.Is(err, framehost.ErrInUse) {
		t.Fatalf("live read removed: %v", err)
	}
	if err := lease.Close(); err != nil {
		t.Fatal(err)
	}
	retained = true
	if err := store.Remove(context.Background(), release.Digest); !errors.Is(err, framehost.ErrInUse) {
		t.Fatalf("durable protection removed: %v", err)
	}
	retained = false
	if err := store.Remove(context.Background(), release.Digest); err != nil {
		t.Fatal(err)
	}
	if _, err := lease.Read(context.Background(), "theme.css"); !errors.Is(err, frame.ErrClosed) {
		t.Fatalf("closed lease read: %v", err)
	}
}

func TestCachedByteDriftAndManifestAliasesAreRefused(t *testing.T) {
	_, manifest, data, _ := packageFixture(t)
	store := storeFixture(t, nil)
	release := installArchive(t, store, data)
	file := filepath.Join(store.directory, release.Digest.String(), "theme.css")
	if err := os.Chmod(file, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("changed cache"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Acquire(context.Background(), release.Digest); !errors.Is(err, ErrIntegrity) {
		t.Fatalf("cache drift: %v", err)
	}
	manifest.Artifacts = []Artifact{{Path: "A/one", Digest: framevalue.Hash(nil)}, {Path: "a/two", Digest: framevalue.Hash(nil)}}
	manifest.Units[0].Resources = nil
	if err := manifest.Validate(); !errors.Is(err, frame.ErrInvalid) {
		t.Fatalf("parent alias: %v", err)
	}
}

func TestManifestDuplicateKeysAreRefused(t *testing.T) {
	if _, err := parseRelease([]byte(`{"package":"p","package":"p","version":"1","artifacts":[],"units":[]}`)); err == nil {
		t.Fatal("duplicate member accepted")
	}
	_, _, _, release := packageFixture(t)
	body, err := json.Marshal(release.Manifest)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := parseRelease(body)
	if err != nil {
		t.Fatal(err)
	}
	if identity, err := parsed.Manifest.Identity(); err != nil || identity != release.Digest {
		t.Fatalf("round trip changed the release identity: %v %v", identity, err)
	}
}

func rewriteArchive(t *testing.T, data []byte, appendFiles func(*zip.Writer)) []byte {
	t.Helper()
	reader, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	var result bytes.Buffer
	writer := zip.NewWriter(&result)
	for _, entry := range reader.File {
		source, err := entry.Open()
		if err != nil {
			t.Fatal(err)
		}
		header := entry.FileHeader
		target, err := writer.CreateHeader(&header)
		if err != nil {
			t.Fatal(err)
		}
		_, err = io.Copy(target, source)
		_ = source.Close()
		if err != nil {
			t.Fatal(err)
		}
	}
	appendFiles(writer)
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return result.Bytes()
}

func TestPublicationSealsTheTreeAndRefusesAnIncompleteRoot(t *testing.T) {
	_, _, archive, _ := packageFixture(t)
	store := storeFixture(t, nil)
	release := installArchive(t, store, archive)
	directory := filepath.Join(store.directory, release.Digest.String())
	if err := filepath.WalkDir(directory, func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if info.Mode().Perm()&0222 != 0 {
			t.Errorf("published path remains writable: %s", name)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	lease, err := store.Acquire(t.Context(), release.Digest)
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Close()
	if err := os.Chmod(directory, 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := lease.Read(t.Context(), "theme.css"); !errors.Is(err, ErrIntegrity) {
		t.Fatalf("unsealed root remained readable: %v", err)
	}
	if _, err := store.Acquire(t.Context(), release.Digest); !errors.Is(err, ErrIntegrity) {
		t.Fatalf("unsealed root accepted a new lease: %v", err)
	}
	if err := lease.Close(); err != nil {
		t.Fatal(err)
	}
	if err := store.Remove(t.Context(), release.Digest); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(directory); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("incomplete publication was not removed: %v", err)
	}
}

func TestProductAdmissionReadsCapturedContentBeforePublication(t *testing.T) {
	directory, _, archive, expected := packageFixture(t)
	manifest, err := json.Marshal(expected.Manifest)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, ManifestName), manifest, 0600); err != nil {
		t.Fatal(err)
	}
	store := storeFixture(t, nil)
	path := filepath.Join(t.TempDir(), "selected.zip")
	if err := os.WriteFile(path, archive, 0600); err != nil {
		t.Fatal(err)
	}
	rejected := errors.New("product rejects this stylesheet")
	check := func(_ context.Context, release Release, files fs.FS) error {
		content, err := fs.ReadFile(files, "theme.css")
		if err != nil || string(content) != "body { color: blue; }\n" || release.Digest != expected.Digest {
			t.Fatalf("inspected a different capture: %q, %s, %v", content, release.Digest, err)
		}
		return rejected
	}
	ctx := t.Context()
	for _, capture := range []func() (Lease, error){
		func() (Lease, error) { return store.ImportDirectory(ctx, directory, check) },
		func() (Lease, error) { return store.ImportArchive(ctx, path, nil, check) },
	} {
		lease, err := capture()
		digests, listErr := store.Digests(ctx)
		if lease.Valid() || !errors.Is(err, rejected) || listErr != nil || len(digests) != 0 {
			t.Fatalf("refusal published content: lease=%v digests=%v errors=%v/%v", lease.Valid(), digests, err, listErr)
		}
	}
	held, err := store.ImportArchive(ctx, path, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	if _, err := store.ImportDirectory(ctx, directory, check); !errors.Is(err, rejected) {
		t.Fatal(err)
	}
	content, err := held.Read(ctx, "theme.css")
	if err != nil || string(content) != "body { color: blue; }\n" {
		t.Fatalf("refusal disturbed original holder: %q, %v", content, err)
	}
}

// removeSealed lets tests delete a tree whose directories the Store sealed
// read-only.
func removeSealed(directory string) error {
	if _, err := os.Lstat(directory); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	err := filepath.WalkDir(directory, func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return os.Chmod(name, privateDirectoryMode)
		}
		return nil
	})
	return errors.Join(err, os.RemoveAll(directory))
}

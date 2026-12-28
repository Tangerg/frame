package distribution

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	jsonv1 "encoding/json"
	json "encoding/json/v2"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Tangerg/frame/internal/testcheck"
	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
)

func TestCachedArchiveStillRequiresItsApprovedPublisher(t *testing.T) {
	ctx := t.Context()
	_, _, files, _ := packageFixture(t)
	archive := filepath.Join(t.TempDir(), "signed.zip")
	testcheck.NoError(t, os.WriteFile(archive, files, 0o600))
	digest := framevalue.Hash(files)
	publisher, signer, err := ed25519.GenerateKey(rand.Reader)
	testcheck.NoError(t, err)
	signature, err := SignArchiveDigest(digest, signer)
	testcheck.NoError(t, err)
	store := storeFixture(t, nil)
	store.trust = func(_ context.Context, origin Source, _ Release) error {
		return VerifyArchiveSignature(origin.ArchiveDigest, publisher, signature)
	}
	original, err := store.ImportArchive(ctx, archive, new(digest), nil)
	testcheck.NoError(t, err)
	defer original.Close()
	host, err := framehost.New(ctx, framehost.Config{Authority: store.admission})
	testcheck.NoError(t, err)
	defer host.Close(ctx)
	driver, err := NewResourceDriver(store)
	testcheck.NoError(t, err)
	testcheck.NoError(t, host.RegisterDriver(driver))
	cached, err := store.Acquire(ctx, original.Snapshot().Digest)
	testcheck.NoError(t, err)
	defer cached.Close()
	config := Installation{ID: "signed-theme", Enabled: true}
	_, err = cached.Install(ctx, host, config)
	testcheck.ErrorIs(t, err, ErrUntrusted, "a content claim invented publisher approval")
	publisher, _, err = ed25519.GenerateKey(rand.Reader)
	testcheck.NoError(t, err)
	_, err = store.ImportArchive(ctx, archive, new(digest), nil)
	testcheck.ErrorIs(t, err, ErrUntrusted, "cached release bypassed the current publisher decision")
	_, err = original.Install(ctx, host, config)
	testcheck.ErrorIs(t, err, ErrUntrusted, "a previously approved lease bypassed the current publisher decision")
	_, err = original.Read(ctx, "theme.css")
	testcheck.ErrorIs(t, err, nil, "policy rotation revoked an existing content lease")
}

func packageFixture(t *testing.T) (string, Manifest, []byte, Release) {
	t.Helper()
	directory := t.TempDir()
	testcheck.NoError(t, os.WriteFile(filepath.Join(directory, "theme.css"), []byte("body { color: blue; }\n"), 0o600))
	manifest := Manifest{Package: "test.theme", Version: "1.0.0", Artifacts: []Artifact{{Path: "theme.css"}}, Units: []Unit{{ID: "theme", Profile: "static-resource", Resources: []string{"theme.css"}}}}
	var archive bytes.Buffer
	release, err := Build(context.Background(), directory, manifest, &archive)
	testcheck.NoError(t, err)
	return directory, manifest, archive.Bytes(), release
}

func storeFixture(t testing.TB, retained func(context.Context, framevalue.Digest) (bool, error)) Store {
	t.Helper()
	if retained == nil {
		retained = func(context.Context, framevalue.Digest) (bool, error) { return false, nil }
	}
	store, err := Open(Config{Directory: t.TempDir(), Admission: framehost.NewAdmission(), Trust: func(context.Context, Source, Release) error { return nil }, Retained: retained})
	testcheck.NoError(t, err)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		testcheck.Check(t, store.Close(ctx))
		testcheck.Check(t, removeSealed(store.directory))
	})
	return store
}

func installArchive(t *testing.T, store Store, data []byte) Release {
	t.Helper()
	lease := importArchive(t, store, data)
	release := lease.Snapshot()
	testcheck.NoError(t, lease.Close())
	return release
}

func importArchive(t *testing.T, store Store, data []byte) Lease {
	t.Helper()
	file := filepath.Join(t.TempDir(), "plugin.zip")
	testcheck.NoError(t, os.WriteFile(file, data, 0o600))
	lease, err := store.ImportArchive(context.Background(), file, new(framevalue.Hash(data)), nil)
	testcheck.NoError(t, err)
	return lease
}

func TestBuildDeterministicAndResourceNeedsNoMethods(t *testing.T) {
	directory, manifest, archive, built := packageFixture(t)
	var second bytes.Buffer
	var other Release
	synctest.Test(t, func(t *testing.T) {
		time.Sleep(24 * time.Hour)
		var err error
		other, err = Build(t.Context(), directory, manifest, &second)
		testcheck.NoError(t, err)
	})
	if !bytes.Equal(archive, second.Bytes()) || built.Digest != other.Digest {
		t.Fatal("same release produced different bytes")
	}
	store := storeFixture(t, nil)
	release := installArchive(t, store, archive)
	if !reflect.DeepEqual(release, built) || len(release.Manifest.Units[0].Exports) != 0 {
		t.Fatal("resource release changed its declaration")
	}
	lease, err := store.Acquire(context.Background(), release.Digest)
	testcheck.NoError(t, err)
	defer lease.Close()
	data, err := lease.Read(context.Background(), "theme.css")
	if err != nil || string(data) != "body { color: blue; }\n" {
		t.Fatalf("resource: %q %v", data, err)
	}
}

func TestCompressibleContentStaysWithinTheDefaultLimits(t *testing.T) {
	source := t.TempDir()
	testcheck.NoError(t, os.WriteFile(filepath.Join(source, "zeros"), make([]byte, 1<<20), 0o600))
	var archive bytes.Buffer
	built, err := Build(t.Context(), source, Manifest{Package: "demo", Version: "1", Artifacts: []Artifact{{Path: "zeros"}}}, &archive)
	testcheck.NoError(t, err)
	file := filepath.Join(t.TempDir(), "plugin.zip")
	testcheck.NoError(t, os.WriteFile(file, archive.Bytes(), 0o600))
	verified, err := VerifyArchive(t.Context(), file, nil, Limits{})
	testcheck.NoError(t, err)
	testcheck.Equal(t, verified.Release.Digest, built.Digest, "verified release")
}

func TestPolicyCannotEditTheReleaseItAssesses(t *testing.T) {
	_, _, archive, built := packageFixture(t)
	file := filepath.Join(t.TempDir(), "plugin.zip")
	testcheck.NoError(t, os.WriteFile(file, archive, 0o600))
	edit := func(release Release) error {
		release.Manifest.Units[0].Resources[0] = "edited.css"
		return nil
	}
	store := storeFixture(t, nil)
	store.trust = func(_ context.Context, _ Source, release Release) error { return edit(release) }
	lease, err := store.ImportArchive(t.Context(), file, nil, func(_ context.Context, release Release, _ fs.FS) error { return edit(release) })
	testcheck.NoError(t, err)
	defer lease.Close()
	if !reflect.DeepEqual(lease.Snapshot(), built) {
		t.Fatalf("policy edited the release: %+v", lease.Snapshot())
	}
}

func TestBuildReturnsTheDetachedManifestItArchived(t *testing.T) {
	directory, manifest, _, _ := packageFixture(t)
	manifest.Units[0].Exports = []Export{}
	var out bytes.Buffer
	built, err := Build(t.Context(), directory, manifest, &out)
	testcheck.NoError(t, err)
	store := storeFixture(t, nil)
	verified := installArchive(t, store, out.Bytes())
	if !reflect.DeepEqual(built, verified) {
		t.Error("build and archive validation projected different manifests for the same release")
	}
	manifest.Units[0].Resources[0] = "edited.css"
	testcheck.Equal(t, built.Manifest.Units[0].Resources[0], "theme.css", "the author manifest can change the published release")
}

func TestRepeatedImportUsesOneCanonicalRelease(t *testing.T) {
	source, _, archive, _ := packageFixture(t)
	store := storeFixture(t, nil)
	first := installArchive(t, store, archive)
	data, err := jsonv1.Marshal(first.Manifest)
	testcheck.NoError(t, err)
	var input map[string]jsonv1.RawMessage
	testcheck.NoError(t, jsonv1.Unmarshal(data, &input))
	input["dependencies"] = jsonv1.RawMessage(`[]`)
	data, err = jsonv1.Marshal(input)
	testcheck.NoError(t, err)
	testcheck.NoError(t, os.WriteFile(filepath.Join(source, ManifestName), data, 0o600))
	var trusted Release
	checks := 0
	store.trust = func(_ context.Context, _ Source, release Release) error {
		checks++
		trusted = release
		return nil
	}
	lease, err := store.ImportDirectory(t.Context(), source, nil)
	testcheck.NoError(t, err)
	defer lease.Close()
	inspected, err := store.Inspect(t.Context(), first.Digest)
	testcheck.NoError(t, err)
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
	testcheck.NoError(t, err)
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
	testcheck.NoError(t, errors.Join(lease.Close(), again.Close()))
	testcheck.NoError(t, os.Chmod(filepath.Join(store.directory, first.Digest.String()), 0o700))
	if _, err := store.ImportDirectory(t.Context(), source, nil); !errors.Is(err, ErrUntrusted) {
		t.Fatal(err)
	}
	_, err = store.Inspect(t.Context(), first.Digest)
	testcheck.ErrorIs(t, err, ErrIntegrity, "rejected recovery exposed cached tree")
	testcheck.ErrorIs(t, store.Remove(t.Context(), first.Digest), nil, "refused cached projection retained a leaked lease")
}

func TestManifestDependencyChangesCreateDistinctImmutableReleases(t *testing.T) {
	source, manifest, _, _ := packageFixture(t)
	store := storeFixture(t, nil)
	var releases []Release
	for _, name := range []string{"first", "second"} {
		manifest.Dependencies = []Dependency{{Package: "dependency", Release: framevalue.Hash([]byte(name))}}
		var archive bytes.Buffer
		built, err := Build(t.Context(), source, manifest, &archive)
		testcheck.NoError(t, err)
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

func TestUnportablePathsAndSymlinksAreRefusedBeforeTrust(t *testing.T) {
	_, _, valid, _ := packageFixture(t)
	refuse := func(t *testing.T, appendFiles func(*zip.Writer)) {
		t.Helper()
		data := rewriteArchive(t, valid, appendFiles)
		file := filepath.Join(t.TempDir(), "bad.zip")
		testcheck.NoError(t, os.WriteFile(file, data, 0o600))
		_, err := VerifyArchive(t.Context(), file, nil, DefaultLimits())
		testcheck.ErrorIs(t, err, frame.ErrInvalid, "archive verification")
		store := storeFixture(t, nil)
		store.trust = func(context.Context, Source, Release) error {
			t.Error("trust judged an invalid archive")
			return nil
		}
		_, err = store.ImportArchive(t.Context(), file, nil, nil)
		testcheck.ErrorIs(t, err, frame.ErrInvalid, "archive import")
	}
	for _, names := range [][]string{
		{"../escape"}, {"/absolute"}, {`a\b`}, {"a:b"}, {"\u00e9.css"}, {"trailing."}, {"con.txt"}, {"COM1.css"},
		{"THEME.CSS"}, {"theme.css/nested"}, {"assets/one.css", "Assets/two.css"}, {"assets/one.css", "Assets/"},
		{"assets/one.css", "assets"}, {"assets/", "assets/"},
	} {
		t.Run(names[len(names)-1], func(t *testing.T) {
			refuse(t, func(writer *zip.Writer) {
				for _, name := range names {
					_, err := writer.Create(name)
					testcheck.NoError(t, err)
				}
			})
		})
	}
	t.Run("symlink", func(t *testing.T) {
		refuse(t, func(writer *zip.Writer) {
			header := &zip.FileHeader{Name: "link"}
			header.SetMode(os.ModeSymlink | 0o777)
			file, err := writer.CreateHeader(header)
			testcheck.NoError(t, err)
			_, err = file.Write([]byte("/tmp/outside"))
			testcheck.NoError(t, err)
		})
	})
}

func TestArchiveDigestLimitsAndTrust(t *testing.T) {
	_, _, data, _ := packageFixture(t)
	store := storeFixture(t, nil)
	file := filepath.Join(t.TempDir(), "plugin.zip")
	_ = os.WriteFile(file, data, 0o600)
	_, err := store.ImportArchive(context.Background(), file, new(framevalue.Hash([]byte("different"))), nil)
	testcheck.ErrorIs(t, err, ErrIntegrity, "digest")
	reader, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	testcheck.NoError(t, err)
	var expanded int64
	for _, entry := range reader.File {
		expanded += int64(entry.UncompressedSize64)
	}
	store.limits.MaxExpandedBytes = expanded
	_, err = VerifyArchive(t.Context(), file, nil, store.limits)
	testcheck.ErrorIs(t, err, nil, "exact expanded size")
	store.limits.MaxExpandedBytes--
	_, err = VerifyArchive(t.Context(), file, nil, store.limits)
	testcheck.ErrorIs(t, err, frame.ErrCapacity, "expanded size verification")
	_, err = store.ImportArchive(context.Background(), file, new(framevalue.Hash(data)), nil)
	testcheck.ErrorIs(t, err, frame.ErrCapacity, "size")
	store.limits = DefaultLimits()
	store.limits.MaxManifestBytes = 1
	_, err = VerifyArchive(t.Context(), file, nil, store.limits)
	testcheck.ErrorIs(t, err, frame.ErrCapacity, "manifest size")
	store.limits = DefaultLimits()
	store.trust = func(context.Context, Source, Release) error { return errors.New("publisher is not approved") }
	_, err = store.ImportArchive(context.Background(), file, new(framevalue.Hash(data)), nil)
	testcheck.ErrorIs(t, err, ErrUntrusted, "trust")
	entries, err := os.ReadDir(store.directory)
	if err != nil || len(entries) != 0 {
		t.Fatalf("rejected staging remained: %v %v", entries, err)
	}
}

func TestDirectorySnapshotCannotFollowLaterSourceChanges(t *testing.T) {
	_, _, data, _ := packageFixture(t)
	root := t.TempDir()
	archive, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	testcheck.NoError(t, err)
	for _, entry := range archive.File {
		reader, err := entry.Open()
		testcheck.NoError(t, err)
		body, err := io.ReadAll(reader)
		_ = reader.Close()
		testcheck.NoError(t, err)
		testcheck.NoError(t, os.WriteFile(filepath.Join(root, entry.Name), body, 0o600))
	}
	store := storeFixture(t, nil)
	lease, err := store.ImportDirectory(context.Background(), root, nil)
	testcheck.NoError(t, err)
	defer lease.Close()
	testcheck.NoError(t, os.WriteFile(filepath.Join(root, "theme.css"), []byte("changed source"), 0o600))
	actual, err := lease.Read(context.Background(), "theme.css")
	if err != nil || string(actual) != "body { color: blue; }\n" {
		t.Fatalf("source replaced release: %q %v", actual, err)
	}
	_, err = store.ImportDirectory(context.Background(), root, nil)
	testcheck.ErrorIs(t, err, ErrIntegrity, "drift source accepted")
}

func TestReadAndDurableProtectionPreventCollection(t *testing.T) {
	_, _, data, _ := packageFixture(t)
	retained := true
	store := storeFixture(t, func(context.Context, framevalue.Digest) (bool, error) { return retained, nil })
	release := installArchive(t, store, data)
	lease, err := store.Acquire(context.Background(), release.Digest)
	testcheck.NoError(t, err)
	retained = false
	testcheck.ErrorIs(t, store.Remove(context.Background(), release.Digest), framehost.ErrInUse, "live read removed")
	testcheck.NoError(t, lease.Close())
	retained = true
	testcheck.ErrorIs(t, store.Remove(context.Background(), release.Digest), framehost.ErrInUse, "durable protection removed")
	retained = false
	testcheck.NoError(t, store.Remove(context.Background(), release.Digest))
	_, err = lease.Read(context.Background(), "theme.css")
	testcheck.ErrorIs(t, err, frame.ErrClosed, "closed lease read")
}

func TestChangedCacheContentIsRefusedEvenByAReimport(t *testing.T) {
	_, _, archive, _ := packageFixture(t)
	store := storeFixture(t, nil)
	release := installArchive(t, store, archive)
	artifact := filepath.Join(store.directory, release.Digest.String(), "theme.css")
	testcheck.NoError(t, os.Chmod(artifact, 0o600))
	testcheck.NoError(t, os.WriteFile(artifact, []byte("changed cache"), 0o600))
	_, err := store.Acquire(t.Context(), release.Digest)
	testcheck.ErrorIs(t, err, ErrIntegrity, "acquire")
	file := filepath.Join(t.TempDir(), "plugin.zip")
	testcheck.NoError(t, os.WriteFile(file, archive, 0o600))
	lease, err := store.ImportArchive(t.Context(), file, nil, nil)
	testcheck.ErrorIs(t, errors.Join(err, lease.Close()), ErrIntegrity, "reimport")
}

func TestManifestDuplicateKeysAreRefused(t *testing.T) {
	_, err := parseRelease([]byte(`{"package":"p","package":"p","version":"1","artifacts":[],"units":[]}`))
	testcheck.Error(t, err, "duplicate member accepted")
	_, _, _, release := packageFixture(t)
	body, err := jsonv1.Marshal(release.Manifest)
	testcheck.NoError(t, err)
	parsed, err := parseRelease(body)
	testcheck.NoError(t, err)
	if identity, err := parsed.Manifest.Identity(); err != nil || identity != release.Digest {
		t.Fatalf("round trip changed the release identity: %v %v", identity, err)
	}
}

func rewriteArchive(t *testing.T, data []byte, appendFiles func(*zip.Writer)) []byte {
	t.Helper()
	reader, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	testcheck.NoError(t, err)
	var result bytes.Buffer
	writer := zip.NewWriter(&result)
	for _, entry := range reader.File {
		source, err := entry.Open()
		testcheck.NoError(t, err)
		header := entry.FileHeader
		target, err := writer.CreateHeader(&header)
		testcheck.NoError(t, err)
		_, err = io.Copy(target, source)
		_ = source.Close()
		testcheck.NoError(t, err)
	}
	appendFiles(writer)
	testcheck.NoError(t, writer.Close())
	return result.Bytes()
}

func TestPublicationSealsTheTreeAndRefusesAnIncompleteRoot(t *testing.T) {
	_, _, archive, _ := packageFixture(t)
	store := storeFixture(t, nil)
	release := installArchive(t, store, archive)
	directory := filepath.Join(store.directory, release.Digest.String())
	testcheck.NoError(t, filepath.WalkDir(directory, func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if info.Mode().Perm()&0o222 != 0 {
			t.Errorf("published path remains writable: %s", name)
		}
		return nil
	}))
	lease, err := store.Acquire(t.Context(), release.Digest)
	testcheck.NoError(t, err)
	defer lease.Close()
	testcheck.NoError(t, os.Chmod(directory, 0o700))
	_, err = lease.Read(t.Context(), "theme.css")
	testcheck.ErrorIs(t, err, ErrIntegrity, "unsealed root remained readable")
	_, err = store.Acquire(t.Context(), release.Digest)
	testcheck.ErrorIs(t, err, ErrIntegrity, "unsealed root accepted a new lease")
	testcheck.NoError(t, lease.Close())
	testcheck.NoError(t, store.Remove(t.Context(), release.Digest))
	_, err = os.Stat(directory)
	testcheck.ErrorIs(t, err, os.ErrNotExist, "incomplete publication was not removed")
}

func TestProductAdmissionReadsCapturedContentBeforePublication(t *testing.T) {
	directory, _, archive, expected := packageFixture(t)
	manifest, err := jsonv1.Marshal(expected.Manifest)
	testcheck.NoError(t, err)
	testcheck.NoError(t, os.WriteFile(filepath.Join(directory, ManifestName), manifest, 0o600))
	store := storeFixture(t, nil)
	path := filepath.Join(t.TempDir(), "selected.zip")
	testcheck.NoError(t, os.WriteFile(path, archive, 0o600))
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
	testcheck.NoError(t, err)
	defer held.Close()
	if _, err := store.ImportDirectory(ctx, directory, check); !errors.Is(err, rejected) {
		t.Fatal(err)
	}
	content, err := held.Read(ctx, "theme.css")
	if err != nil || string(content) != "body { color: blue; }\n" {
		t.Fatalf("refusal disturbed original holder: %q, %v", content, err)
	}
}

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

func TestContractRoleIsPartOfNominalIdentity(t *testing.T) {
	service := frame.ContractRef{Name: "example/report", Version: "1", Digest: framevalue.Hash([]byte("service")), Kind: frame.ServiceKind, Mode: frame.PortableMode}
	point := service
	point.Kind, point.Digest = frame.PointKind, framevalue.Hash([]byte("point"))
	metadata, err := framevalue.EncodeJSON("report")
	testcheck.NoError(t, err)
	manifest := Manifest{Package: "example.report", Version: "1", AdditionalContracts: []frame.ContractRef{service},
		Units: []Unit{{ID: "report", Profile: frame.NativeGo, Exports: []Export{{
			ExportDeclaration: frame.ExportDeclaration{Name: "report", Contract: point}, Metadata: metadata,
		}}}},
	}
	testcheck.ErrorIs(t, manifest.Validate(), nil, "service and consuming point cannot share their nominal name")
	changed := service
	changed.Digest = framevalue.Hash([]byte("changed service"))
	manifest.AdditionalContracts = nil
	manifest.Units[0].Imports = []frame.ImportRequirement{{Slot: "reader", Contract: service}}
	manifest.Units = append(manifest.Units, Unit{ID: "provider", Profile: frame.NativeGo,
		Exports: []Export{{ExportDeclaration: frame.ExportDeclaration{Name: "read", Contract: service}}},
	})
	testcheck.ErrorIs(t, manifest.Validate(), nil, "the same service may appear in several units")
	manifest.Units[1].Exports[0].Contract = changed
	testcheck.ErrorIs(t, manifest.Validate(), frame.ErrInvalid, "one nominal service version admitted two descriptors")
	manifest.Units[1].Exports[0].Contract = service
	manifest.AdditionalContracts = []frame.ContractRef{point}
	testcheck.ErrorIs(t, manifest.Validate(), frame.ErrInvalid, "a unit contract was also admitted as additional")
	manifest.AdditionalContracts = nil
	manifest.Units[0].Exports[0].Contract = service
	testcheck.ErrorIs(t, manifest.Validate(), frame.ErrInvalid, "a service export was relabeled as a point contribution")
}

func TestExplicitNullPointMetadataSurvivesAuthorEncoding(t *testing.T) {
	point := frame.ContractRef{Name: "example/actions", Version: "1", Digest: framevalue.Hash([]byte("point")), Kind: frame.PointKind, Mode: frame.PortableMode}
	metadata, err := framevalue.ParseJSON([]byte(framevalue.Null))
	testcheck.NoError(t, err)
	manifest := Manifest{Package: "example.actions", Version: "1", Artifacts: []Artifact{},
		Units: []Unit{{ID: "actions", Profile: frame.NativeGo, Exports: []Export{{
			ExportDeclaration: frame.ExportDeclaration{Name: "action", Contract: point}, Metadata: metadata,
		}}}},
	}
	original, err := manifest.Identity()
	testcheck.NoError(t, err)
	encoded, err := json.Marshal(manifest)
	testcheck.NoError(t, err)
	decoded, err := parseRelease(encoded)
	testcheck.NoError(t, err)
	actual, err := decoded.Manifest.Identity()
	if err != nil || original != actual || decoded.Manifest.Units[0].Exports[0].Metadata != metadata {
		t.Fatalf("the author writer changed explicit null to omission: %s, %v", encoded, err)
	}
	manifest.Units[0].Exports[0].Metadata = framevalue.JSON{}
	omitted, err := manifest.Identity()
	if err != nil || original == omitted {
		t.Fatalf("omitted and explicit null metadata must identify distinct releases: %v", err)
	}
}

func TestManifestParsingValidatesItsArtifactAndContractInventory(t *testing.T) {
	digest := framevalue.Hash([]byte("artifact"))
	contract, err := frame.NewContract[string]("inventory.contract", "1")
	testcheck.NoError(t, err)
	for _, test := range []struct {
		name      string
		artifacts []Artifact
		contracts []frame.ContractRef
	}{
		{name: "escaping path", artifacts: []Artifact{{Path: "../escape", Digest: digest}}},
		{name: "negative size", artifacts: []Artifact{{Path: "asset.txt", Digest: digest, Size: -1}}},
		{name: "duplicate path", artifacts: []Artifact{{Path: "asset.txt", Digest: digest}, {Path: "asset.txt", Digest: digest}}},
		{name: "incomplete contract", contracts: []frame.ContractRef{{Name: "incomplete"}}},
		{name: "duplicate contract", contracts: []frame.ContractRef{contract.Ref(), contract.Ref()}},
	} {
		t.Run(test.name, func(t *testing.T) {
			manifest := Manifest{Package: "inventory.package", Version: "1", Artifacts: test.artifacts, AdditionalContracts: test.contracts, Units: []Unit{}}
			if manifest.Artifacts == nil {
				manifest.Artifacts = []Artifact{}
			}
			encoded, err := json.Marshal(manifest)
			testcheck.NoError(t, err)
			_, err = parseRelease(encoded)
			testcheck.ErrorIs(t, err, frame.ErrInvalid, "invalid inventory was admitted")
		})
	}
}

func TestManifestFindsUnitsAndArtifactsByIdentity(t *testing.T) {
	manifest := Manifest{
		Artifacts: []Artifact{{Path: "bin/tool", Executable: true}},
		Units:     []Unit{{ID: "main"}},
	}
	if unit, found := manifest.Unit("main"); !found || unit.ID != "main" {
		t.Fatalf("declared unit was not found: %+v", unit)
	}
	if artifact, found := manifest.Artifact("bin/tool"); !found || !artifact.Executable {
		t.Fatalf("declared artifact was not found: %+v", artifact)
	}
	if _, found := manifest.Unit("other"); found {
		t.Fatal("undeclared unit was found")
	}
	if _, found := manifest.Artifact("bin/other"); found {
		t.Fatal("undeclared artifact was found")
	}
}

type analyzerDriver struct{ prepared int }

func (*analyzerDriver) Profile() frame.Profile { return "example-analyzer" }

func (d *analyzerDriver) Prepare(context.Context, framehost.Setup) ([]frame.ExportValue, error) {
	d.prepared++
	return nil, nil
}

func (*analyzerDriver) ValidateArchiveUnit(_ frame.ReleaseRef, unit Unit) error {
	if len(unit.Resources) != 1 || unit.Resources[0] != "rules.txt" {
		return errors.New("analyzer requires rules.txt")
	}
	return nil
}

func TestVerifyArchiveDoesNotNeedTemporaryStorage(t *testing.T) {
	_, _, data, release := packageFixture(t)
	archive := filepath.Join(t.TempDir(), "example.zip")
	testcheck.NoError(t, os.WriteFile(archive, data, 0o600))
	missing := filepath.Join(t.TempDir(), "missing")
	for _, variable := range []string{"TMPDIR", "TMP", "TEMP"} {
		t.Setenv(variable, missing)
	}
	digest := framevalue.Hash(data)
	verified, err := VerifyArchive(t.Context(), archive, &digest, DefaultLimits())
	if err != nil || verified.ArchiveDigest != digest || verified.Release.Digest != release.Digest {
		t.Fatalf("archive verification needs a private staging directory: %+v, %v", verified, err)
	}
}

func TestExternalProfileArchiveNeedsItsHostDriver(t *testing.T) {
	ctx := t.Context()
	root := t.TempDir()
	testcheck.NoError(t, os.WriteFile(filepath.Join(root, "rules.txt"), []byte("rules"), 0o600))
	driver := new(analyzerDriver)
	manifest := Manifest{Package: "example", Version: "1", Artifacts: []Artifact{{Path: "rules.txt"}}, Units: []Unit{{ID: "check", Profile: driver.Profile(), Resources: []string{"rules.txt"}}}}
	var buf bytes.Buffer
	built, err := Build(ctx, root, manifest, &buf)
	testcheck.NoError(t, err)
	name := filepath.Join(t.TempDir(), "example.zip")
	testcheck.NoError(t, os.WriteFile(name, buf.Bytes(), 0o600))
	digest := framevalue.Hash(buf.Bytes())
	for _, pin := range []*framevalue.Digest{nil, &digest} {
		verified, err := VerifyArchive(ctx, name, pin, DefaultLimits())
		if err != nil || verified.ArchiveDigest != digest || verified.Release.Digest != built.Digest {
			t.Fatalf("archive evidence changed: %+v, %v", verified, err)
		}
	}
	wrong := framevalue.Hash([]byte("another archive"))
	_, err = VerifyArchive(ctx, name, &wrong, DefaultLimits())
	testcheck.ErrorIs(t, err, ErrIntegrity, "incorrect archive pin was admitted")
	gate := framehost.NewAdmission()
	cache := t.TempDir()
	t.Cleanup(func() { testcheck.Check(t, removeSealed(cache)) })
	store, err := Open(Config{Directory: cache, Admission: gate, Trust: func(context.Context, Source, Release) error { return nil }, Retained: func(context.Context, framevalue.Digest) (bool, error) { return false, nil }})
	testcheck.NoError(t, err)
	defer store.Close(ctx)
	lease, err := store.ImportArchive(ctx, name, new(digest), nil)
	testcheck.NoError(t, err)
	defer lease.Close()
	host, err := framehost.New(ctx, framehost.Config{Authority: gate})
	testcheck.NoError(t, err)
	defer host.Close(ctx)
	config := Installation{ID: "analysis", Enabled: true}
	if _, err = lease.Install(ctx, host, config); !errors.Is(err, framehost.ErrUnavailable) {
		t.Fatalf("unknown execution profile: %v", err)
	}
	testcheck.NoError(t, host.RegisterDriver(driver))
	record, err := lease.Install(ctx, host, config)
	testcheck.NoError(t, err)
	testcheck.Equal(t, driver.prepared, 0, "inspection or installation executed code")
	plan, err := host.Plan(ctx, framehost.PlanRequest{UnitRoots: []frame.UnitRef{{InstallationID: record.ID, Release: record.Release, UnitID: "check"}}})
	testcheck.NoError(t, err)
	_, err = host.Activate(ctx, plan)
	testcheck.NoError(t, err)
	testcheck.Equal(t, driver.prepared, 1, "execution count")
}

type busyValidator struct {
	analyzerDriver
	meanwhile func()
}

func (d *busyValidator) ValidateArchiveUnit(frame.ReleaseRef, Unit) error {
	d.meanwhile()
	return nil
}

func TestInstallKeepsTheContentOfALeaseThatClosesMeanwhile(t *testing.T) {
	ctx := t.Context()
	source, manifest, _, _ := packageFixture(t)
	driver := new(busyValidator)
	manifest.Units[0].Profile = driver.Profile()
	var archive bytes.Buffer
	release, err := Build(ctx, source, manifest, &archive)
	testcheck.NoError(t, err)
	store := storeFixture(t, nil)
	lease := importArchive(t, store, archive.Bytes())
	driver.meanwhile = func() {
		testcheck.NoError(t, lease.Close())
		testcheck.ErrorIs(t, store.Remove(ctx, release.Digest), framehost.ErrInUse, "removal during installation")
	}
	host, err := framehost.New(ctx, framehost.Config{Authority: store.admission, Drivers: []framehost.Driver{driver}})
	testcheck.NoError(t, err)
	defer host.Close(ctx)
	_, err = lease.Install(ctx, host, Installation{ID: "analysis"})
	testcheck.NoError(t, err)
}

type resourceCapacityDriver struct{ ResourceDriver }

func (d resourceCapacityDriver) Prepare(ctx context.Context, setup framehost.Setup) ([]frame.ExportValue, error) {
	for {
		_, err := setup.Cleanup("occupied", func() error { return nil })
		if errors.Is(err, frame.ErrCapacity) {
			break
		}
		if err != nil {
			return nil, err
		}
	}
	return d.ResourceDriver.Prepare(ctx, setup)
}

func TestResourceDriverReservesCleanupBeforeOpeningContent(t *testing.T) {
	ctx := t.Context()
	_, _, archive, _ := packageFixture(t)
	store := storeFixture(t, nil)
	lease := importArchive(t, store, archive)
	defer lease.Close()
	driver, err := NewResourceDriver(store)
	testcheck.NoError(t, err)
	host, err := framehost.New(ctx, framehost.Config{Authority: store.admission, Drivers: []framehost.Driver{resourceCapacityDriver{driver}}})
	testcheck.NoError(t, err)
	t.Cleanup(func() {
		_, err := host.Close(context.Background())
		testcheck.Check(t, err)
	})
	record, err := lease.Install(ctx, host, Installation{ID: "theme", Enabled: true})
	testcheck.NoError(t, err)
	testcheck.NoError(t, lease.Close())
	plan, err := host.Plan(ctx, framehost.PlanRequest{UnitRoots: []frame.UnitRef{{InstallationID: record.ID, Release: record.Release, UnitID: "theme"}}})
	testcheck.NoError(t, err)
	testcheck.NoError(t, store.Close(ctx))
	_, err = host.Activate(ctx, plan)
	testcheck.ErrorIs(t, err, frame.ErrCapacity, "content was opened before release capacity was reserved")
}

func TestStaticPointPublishesItsArchivedExportMetadata(t *testing.T) {
	ctx := t.Context()
	point, err := frame.NewPoint[framevalue.JSON, *Resources]("theme.options", "1")
	testcheck.NoError(t, err)
	metadata, err := framevalue.ParseJSON([]byte(`{"count":9007199254740993}`))
	testcheck.NoError(t, err)
	source, manifest, _, _ := packageFixture(t)
	manifest.Units[0].Exports = []Export{{ExportDeclaration: frame.ExportDeclaration{Name: "theme", Contract: point.Ref()}, Metadata: metadata}}
	var archive bytes.Buffer
	_, err = Build(ctx, source, manifest, &archive)
	testcheck.NoError(t, err)
	store := storeFixture(t, nil)
	lease := importArchive(t, store, archive.Bytes())
	defer lease.Close()
	driver, err := NewResourceDriver(store)
	testcheck.NoError(t, err)
	host, err := framehost.New(ctx, framehost.Config{Authority: store.admission, Drivers: []framehost.Driver{driver}})
	testcheck.NoError(t, err)
	t.Cleanup(func() {
		_, err := host.Close(context.Background())
		testcheck.Check(t, err)
	})
	testcheck.NoError(t, host.Register(point))
	record, err := lease.Install(ctx, host, Installation{ID: "colors", Enabled: true})
	testcheck.NoError(t, err)
	root := frame.UnitRef{ReleaseRef: frame.ReleaseRef{InstallationID: record.ID, Release: record.Release}, UnitID: "theme"}.Export("theme", point.Ref())
	plan, err := host.Plan(ctx, framehost.PlanRequest{Roots: []frame.ExportRef{root}})
	testcheck.NoError(t, err)
	_, err = host.Activate(ctx, plan)
	testcheck.NoError(t, err)
	snapshot, err := host.Snapshot(ctx, "", point.Ref())
	testcheck.NoError(t, err)
	candidates, err := framehost.Candidates(snapshot, point)
	if err != nil || len(candidates) != 1 || candidates[0].Source() != root || candidates[0].Metadata != metadata {
		t.Fatalf("archived point changed at publication: %+v %v", candidates, err)
	}
}

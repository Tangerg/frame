package main

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	jsonv1 "encoding/json"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/Tangerg/frame/internal/testcheck"
	browserauthor "github.com/Tangerg/frame/runtime/browser/author"
	"github.com/Tangerg/frame/runtime/distribution"
	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
)

func TestPackageAndVerifyPreserveTheExactArtifactAndRefusePartialOutput(t *testing.T) {
	source := t.TempDir()
	testcheck.NoError(t, os.WriteFile(filepath.Join(source, "theme.css"), []byte("body { color: blue }\n"), 0o600))
	manifest := distribution.Manifest{
		Package: "example.theme", Version: "1.0.0",
		Artifacts:    []distribution.Artifact{{Path: "theme.css"}},
		Units:        []distribution.Unit{{ID: "theme", Profile: frame.StaticResource, Resources: []string{"theme.css"}}},
		Dependencies: []distribution.Dependency{{Package: "example.dependency", Release: framevalue.Hash([]byte("original dependency"))}},
	}
	writeManifest := func() {
		t.Helper()
		data, err := jsonv1.Marshal(manifest)
		testcheck.NoError(t, err)
		testcheck.NoError(t, os.WriteFile(filepath.Join(source, distribution.ManifestName), data, 0o600))
	}
	writeManifest()
	archive := filepath.Join(t.TempDir(), "theme.zip")
	var output bytes.Buffer
	testcheck.NoError(t, runPackage([]string{"--source", source, "--out", archive}, &output))
	var report packageReceipt
	testcheck.NoError(t, jsonv1.Unmarshal(output.Bytes(), &report))
	if len(report.Manifest.Dependencies) != 1 || report.Manifest.Dependencies[0] != manifest.Dependencies[0] {
		t.Fatal("package command lost canonical manifest dependencies")
	}
	data, err := os.ReadFile(archive)
	if err != nil || report.ArchiveDigest != framevalue.Hash(data) {
		t.Fatalf("archive receipt: %v, %v", report.ArchiveDigest, err)
	}
	output.Reset()
	testcheck.NoError(t, runVerify([]string{archive, "--digest", report.ArchiveDigest.String()}, &output))
	var verified inspection
	if err := jsonv1.Unmarshal(output.Bytes(), &verified); err != nil || verified.ReleaseDigest != report.ReleaseDigest {
		t.Fatalf("verified identity: %v, %v", verified.ReleaseDigest, err)
	}
	testcheck.ErrorIs(t, runPackage([]string{"--source", source, "--out", archive}, &output), os.ErrExist, "overwrote an existing artifact")
	if actual, err := os.ReadFile(archive); err != nil || !bytes.Equal(actual, data) {
		t.Fatal("rejected publication changed the original archive")
	}
	testcheck.NoError(t, os.WriteFile(archive, append(data, 'x'), 0o600))
	testcheck.Error(t, runVerify([]string{archive, "--digest", report.ArchiveDigest.String()}, &output), "changed bytes retained the original archive identity")
	manifest.Artifacts = append(manifest.Artifacts, distribution.Artifact{Path: "missing.css"})
	writeManifest()
	incomplete := filepath.Join(t.TempDir(), "incomplete.zip")
	testcheck.Error(t, runPackage([]string{"--source", source, "--out", incomplete}, &output), "missing declared artifact was accepted")
	_, err = os.Stat(incomplete)
	testcheck.ErrorIs(t, err, os.ErrNotExist, "failed publication left an apparent archive")
}

func TestPackageMatchesTheAuthorHostRelease(t *testing.T) {
	source := t.TempDir()
	name := filepath.Join(source, distribution.ManifestName)
	recipe := `{"package":"authored","version":"1","artifacts":[{"path":"view.mjs"}],"units":[{"id":"view","profile":"browser-js","module":{"entry":"view.mjs"}}]}`
	testcheck.NoError(t, os.WriteFile(name, []byte(recipe), 0o600))
	testcheck.NoError(t, os.WriteFile(filepath.Join(source, "view.mjs"), []byte("export const units = []"), 0o600))
	author, err := browserauthor.ReadArtifact(t.Context(), source)
	testcheck.NoError(t, err)
	testcheck.NoError(t, os.WriteFile(name, []byte("\n"+recipe+"\n"), 0o600))
	var output bytes.Buffer
	archive := filepath.Join(t.TempDir(), "author.zip")
	testcheck.NoError(t, runPackage([]string{"--source", source, "--out", archive}, &output))
	verified, err := distribution.VerifyArchive(t.Context(), archive, nil, distribution.Limits{})
	if err != nil || verified.Release.Digest != author.Plugin().Revision() {
		t.Fatalf("archive and installed author disagree: %v, %v, %v", verified.Release.Digest, author.Release(), err)
	}
}

func TestVerificationReportsTheTrustThatItEstablished(t *testing.T) {
	source := t.TempDir()
	testcheck.NoError(t, os.WriteFile(filepath.Join(source, "theme.css"), []byte("x"), 0o600))
	manifest := distribution.Manifest{Package: "theme", Version: "1", Artifacts: []distribution.Artifact{{Path: "theme.css"}}, Units: []distribution.Unit{{ID: "theme", Profile: frame.StaticResource, Resources: []string{"theme.css"}}}}
	data, err := jsonv1.Marshal(manifest)
	testcheck.NoError(t, err)
	input := filepath.Join(source, distribution.ManifestName)
	testcheck.NoError(t, os.WriteFile(input, data, 0o600))
	archive := filepath.Join(t.TempDir(), "theme.zip")
	var output bytes.Buffer
	testcheck.NoError(t, runPackage([]string{"--manifest", input, "--out", archive}, &output))
	output.Reset()
	testcheck.NoError(t, runInspect([]string{archive}, &output))
	var result inspection
	if err = jsonv1.Unmarshal(output.Bytes(), &result); err != nil || result.PublisherTrust != "not_assessed" {
		t.Fatal(result, err)
	}
	policy := filepath.Join(source, "trust.json")
	data, err = jsonv1.Marshal(publisherPolicy{Archives: []framevalue.Digest{result.ArchiveDigest}})
	testcheck.NoError(t, err)
	testcheck.NoError(t, os.WriteFile(policy, data, 0o600))
	output.Reset()
	testcheck.NoError(t, runVerify([]string{archive, "--policy", policy}, &output))
	if err = jsonv1.Unmarshal(output.Bytes(), &result); err != nil || result.PublisherTrust != "pinned_archive" {
		t.Fatal(result, err)
	}
	testcheck.NoError(t, os.WriteFile(policy, []byte(`{"allowedArchiveDigests":[]}`), 0o600))
	if err = runVerify([]string{archive, "--policy", policy}, &output); !errors.Is(err, distribution.ErrUntrusted) {
		t.Fatal(err)
	}
	key, signer, err := ed25519.GenerateKey(rand.Reader)
	testcheck.NoError(t, err)
	signed, err := distribution.SignArchiveDigest(result.ArchiveDigest, signer)
	testcheck.NoError(t, err)
	signature := filepath.Join(source, "theme.sig")
	testcheck.NoError(t, os.WriteFile(signature, signed, 0o600))
	public := filepath.Join(source, "publisher.pem")
	writeKey := func(key ed25519.PublicKey) {
		t.Helper()
		encoded, err := x509.MarshalPKIXPublicKey(key)
		testcheck.NoError(t, err)
		testcheck.NoError(t, os.WriteFile(public, pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: encoded}), 0o600))
	}
	writeKey(key)
	options := []string{archive, "--publisher-key", public, "--signature", signature}
	output.Reset()
	testcheck.NoError(t, runVerify(options, &output))
	if err := jsonv1.Unmarshal(output.Bytes(), &result); err != nil || result.PublisherTrust != publisherSignedArchive {
		t.Fatalf("signature was not reported: %+v, %v", result, err)
	}
	another, _, err := ed25519.GenerateKey(rand.Reader)
	testcheck.NoError(t, err)
	writeKey(another)
	testcheck.ErrorIs(t, runVerify(options, &output), distribution.ErrUntrusted, "intact archive was accepted under another publisher")
}

func TestContractFlagFailureHasOneJSONDiagnostic(t *testing.T) {
	const probe = "FRAME_TEST_INVALID_CONTRACT_FLAG"
	if os.Getenv(probe) == "1" {
		os.Args = []string{"frame", "contract", "--unknown"}
		main()
		return
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestContractFlagFailureHasOneJSONDiagnostic$")
	cmd.Env = append(os.Environ(), probe+"=1")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdout, err := cmd.Output()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 || len(stdout) != 0 {
		t.Fatalf("exit %v, stdout %q", err, stdout)
	}
	var diagnostic struct {
		Version int
		Code    string
	}
	if err := jsonv1.Unmarshal(stderr.Bytes(), &diagnostic); err != nil || diagnostic.Version != 1 || diagnostic.Code != "invalid_request" {
		t.Fatalf("diagnostic %q: %v", stderr.String(), err)
	}
	testcheck.Equal(t, strings.Index(stderr.String(), "\n"), stderr.Len()-1, "the only newline ends the diagnostic")
}

func TestInspectionReportsAReleaseThatNoHostHasJudged(t *testing.T) {
	source := t.TempDir()
	testcheck.NoError(t, os.WriteFile(filepath.Join(source, "plugin"), []byte("not a runnable program\n"), 0o700))
	dependency := frame.ContractRef{
		Name: "example/dependency", Version: "1", Digest: framevalue.Hash([]byte("dependency descriptor")),
		Kind: frame.ServiceKind, Mode: frame.PortableMode,
	}
	manifest := distribution.Manifest{
		Package: "example.consumer", Version: "1",
		Artifacts: []distribution.Artifact{{Path: "plugin", Executable: true}},
		Units: []distribution.Unit{
			{
				ID: "consumer", Profile: frame.LocalProcess,
				Imports:  []frame.ImportRequirement{{Slot: "dependency", Contract: dependency}},
				Variants: []distribution.Variant{{OS: runtime.GOOS, Arch: runtime.GOARCH, Path: "plugin"}},
			},
			{ID: "external", Profile: "example.external"},
		},
	}
	var archive bytes.Buffer
	release, err := distribution.Build(t.Context(), source, manifest, &archive)
	testcheck.NoError(t, err)
	path := filepath.Join(t.TempDir(), "consumer.zip")
	testcheck.NoError(t, os.WriteFile(path, archive.Bytes(), 0o600))
	var output bytes.Buffer
	testcheck.NoError(t, runInspect([]string{path}, &output))
	var result inspection
	testcheck.NoError(t, jsonv1.Unmarshal(output.Bytes(), &result))
	if result.ReleaseDigest != release.Digest || len(result.Manifest.Units[0].Imports) != 1 {
		t.Fatalf("inspection misreported the release: %+v", result)
	}
	for _, command := range []struct {
		name string
		run  func([]string, io.Writer) error
	}{
		{name: "inspect", run: runInspect},
		{name: "verify", run: runVerify},
	} {
		t.Run(command.name, func(t *testing.T) {
			var text bytes.Buffer
			testcheck.NoError(t, command.run([]string{path, "--format", "text"}, &text))
			for _, detail := range []string{
				fmt.Sprintf("archive digest: %s", result.ArchiveDigest),
				fmt.Sprintf("release digest: %s", result.ReleaseDigest),
				"publisher trust: not_assessed",
				"unit: external (profile: example.external)",
			} {
				if !strings.Contains(text.String(), detail) {
					t.Fatalf("report omitted %q: %s", detail, text.String())
				}
			}
		})
	}
}

func TestCommandUsageErrorsHaveInputCategory(t *testing.T) {
	for _, test := range []struct {
		name string
		args []string
	}{
		{name: "missing command"},
		{name: "unknown command", args: []string{"unknown"}},
		{name: "contract flags", args: []string{"contract", "--unknown"}},
		{name: "missing feature", args: []string{"contract"}},
		{name: "package flags", args: []string{"package", "--unknown"}},
		{name: "missing package input", args: []string{"package"}},
		{name: "missing archive", args: []string{"inspect"}},
		{name: "archive flags", args: []string{"inspect", "archive.zip", "--unknown"}},
		{name: "report format", args: []string{"inspect", "archive.zip", "--format", "unknown"}},
		{name: "archive digest", args: []string{"verify", "archive.zip", "--digest", "unknown"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := run(test.args)
			if !errors.Is(err, frame.ErrInvalid) || classifyDiagnostic(err) != diagnosticInvalidRequest {
				t.Fatalf("usage failure lost its input category: %v", err)
			}
		})
	}
}

func TestHelpListsTheFlagsOfACommand(t *testing.T) {
	for _, command := range []struct {
		run  func([]string, io.Writer) error
		flag string
	}{{runPackage, "-manifest"}, {runVerify, "-publisher-key"}} {
		var output bytes.Buffer
		testcheck.ErrorIs(t, command.run([]string{"-h"}, &output), flag.ErrHelp, "help request became another failure")
		if !strings.Contains(output.String(), command.flag) {
			t.Fatalf("help omitted %s: %q", command.flag, output.String())
		}
	}
}

type failedOutput struct{ cause error }

func (w failedOutput) Write([]byte) (int, error) { return 0, w.cause }

func TestArchiveOutputFailurePreservesOperationalCause(t *testing.T) {
	source := t.TempDir()
	testcheck.NoError(t, os.WriteFile(filepath.Join(source, "theme.css"), []byte("x"), 0o600))
	manifest := distribution.Manifest{
		Package:   "theme",
		Version:   "1",
		Artifacts: []distribution.Artifact{{Path: "theme.css"}},
		Units:     []distribution.Unit{{ID: "theme", Profile: frame.StaticResource, Resources: []string{"theme.css"}}},
	}
	data, err := jsonv1.Marshal(manifest)
	testcheck.NoError(t, err)
	testcheck.NoError(t, os.WriteFile(filepath.Join(source, distribution.ManifestName), data, 0o600))
	archive := filepath.Join(t.TempDir(), "theme.zip")
	testcheck.NoError(t, runPackage([]string{"--source", source, "--out", archive}, io.Discard))
	packageOutput := filepath.Join(t.TempDir(), "theme.zip")
	cause := errors.New("output storage unavailable")
	for _, operation := range []struct {
		name string
		run  func() error
	}{
		{name: "package", run: func() error {
			return runPackage([]string{"--source", source, "--out", packageOutput}, failedOutput{cause: cause})
		}},
		{name: "inspect", run: func() error { return runInspect([]string{archive}, failedOutput{cause: cause}) }},
		{name: "inspect text", run: func() error {
			return runInspect([]string{archive, "--format", "text"}, failedOutput{cause: cause})
		}},
	} {
		t.Run(operation.name, func(t *testing.T) {
			err := operation.run()
			if !errors.Is(err, cause) || classifyDiagnostic(err) != diagnosticOperationFailed {
				t.Fatalf("output failure changed its cause or became an input error: %v", err)
			}
		})
	}
}

func TestInvalidArchiveRetainsInputCategory(t *testing.T) {
	archive := filepath.Join(t.TempDir(), "invalid.zip")
	testcheck.NoError(t, os.WriteFile(archive, []byte("invalid archive"), 0o600))
	err := runInspect([]string{archive}, failedOutput{cause: errors.New("unexpected output")})
	if !errors.Is(err, frame.ErrInvalid) || classifyDiagnostic(err) != diagnosticInvalidRequest {
		t.Fatalf("invalid archive lost its input category: %v", err)
	}
}

func TestNewRefusesExistingAuthorDirectory(t *testing.T) {
	directory := t.TempDir()
	file := filepath.Join(directory, "plugins.go")
	original := []byte("author-owned implementation")
	testcheck.NoError(t, os.WriteFile(file, original, 0o600))
	err := runNew([]string{"--out", directory, "--module", "example.org/plugin"}, io.Discard)
	testcheck.ErrorIs(t, err, os.ErrExist, "existing author project was admitted")
	got, err := os.ReadFile(file)
	if err != nil || !bytes.Equal(got, original) {
		t.Fatalf("author source was changed: %q, %v", got, err)
	}
}

func TestNewRejectsModuleInjectionBeforeCreatingDirectory(t *testing.T) {
	for _, module := range []string{"example.org/plugin\nreplace x => y", "../plugin", "example.org/../plugin", "example.org/plugin;command", "Example.org/plugin", "example.org/plugin/v1", "example.org/CON", artifactModule} {
		directory := filepath.Join(t.TempDir(), "plugin")
		err := runNew([]string{"--out", directory, "--module", module}, io.Discard)
		if !errors.Is(err, frame.ErrInvalid) {
			t.Fatalf("invalid module path was admitted: %q, %v", module, err)
		}
		_, err = os.Stat(directory)
		testcheck.ErrorIs(t, err, os.ErrNotExist, "invalid input created a project")
	}
}

func TestNewRejectsNoncanonicalDependencyBeforeCreatingDirectory(t *testing.T) {
	for _, version := range []string{"v0.01.0", "v0.5.0-alpha..1", "v0.5", "v1.0.0", "v0.5.0+metadata"} {
		directory := filepath.Join(t.TempDir(), "plugin")
		err := runNew([]string{"--out", directory, "--module", "example.org/plugin", "--version", version}, io.Discard)
		if !errors.Is(err, frame.ErrInvalid) {
			t.Fatalf("invalid dependency version was admitted: %q, %v", version, err)
		}
		_, err = os.Stat(directory)
		testcheck.ErrorIs(t, err, os.ErrNotExist, "invalid version created a project")
	}
}

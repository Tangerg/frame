package main

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	browserauthor "github.com/Tangerg/frame/sdk/go/browser/author"
	"github.com/Tangerg/frame/sdk/go/distribution"
	framehost "github.com/Tangerg/frame/sdk/go/host"
	"github.com/Tangerg/frame/sdk/go/value"
)

func TestPackageAndVerifyPreserveTheExactArtifactAndRefusePartialOutput(t *testing.T) {
	source := t.TempDir()
	if err := os.WriteFile(filepath.Join(source, "theme.css"), []byte("body { color: blue }\n"), 0600); err != nil {
		t.Fatal(err)
	}
	manifest := distribution.Manifest{
		Package: "example.theme", Version: "1.0.0",
		Artifacts:    []distribution.Artifact{{Path: "theme.css"}},
		Units:        []distribution.Unit{{ID: "theme", Profile: framehost.StaticResource, Resources: []string{"theme.css"}}},
		Dependencies: []distribution.Dependency{{Package: "example.dependency", Release: value.Hash([]byte("original dependency"))}},
	}
	writeManifest := func() {
		t.Helper()
		data, err := json.Marshal(manifest)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(source, distribution.ManifestName), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	writeManifest()
	archive := filepath.Join(t.TempDir(), "theme.zip")
	var output bytes.Buffer
	if err := runPackage([]string{"--source", source, "--out", archive}, &output); err != nil {
		t.Fatal(err)
	}
	var report packageReceipt
	if err := json.Unmarshal(output.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	if len(report.Manifest.Dependencies) != 1 || report.Manifest.Dependencies[0] != manifest.Dependencies[0] {
		t.Fatal("package command lost canonical manifest dependencies")
	}
	data, err := os.ReadFile(archive)
	if err != nil || report.ArchiveDigest != value.Hash(data) {
		t.Fatalf("archive receipt: %v, %v", report.ArchiveDigest, err)
	}
	output.Reset()
	if err := runVerify([]string{archive, "--digest", report.ArchiveDigest.String()}, &output); err != nil {
		t.Fatal(err)
	}
	var verified inspection
	if err := json.Unmarshal(output.Bytes(), &verified); err != nil || verified.ReleaseDigest != report.ReleaseDigest {
		t.Fatalf("verified identity: %v, %v", verified.ReleaseDigest, err)
	}
	if err := runPackage([]string{"--source", source, "--out", archive}, &output); !errors.Is(err, os.ErrExist) {
		t.Fatalf("overwrote an existing artifact: %v", err)
	}
	if actual, err := os.ReadFile(archive); err != nil || !bytes.Equal(actual, data) {
		t.Fatal("rejected publication changed the original archive")
	}
	if err := os.WriteFile(archive, append(data, 'x'), 0600); err != nil {
		t.Fatal(err)
	}
	if err := runVerify([]string{archive, "--digest", report.ArchiveDigest.String()}, &output); err == nil {
		t.Fatal("changed bytes retained the original archive identity")
	}
	manifest.Artifacts = append(manifest.Artifacts, distribution.Artifact{Path: "missing.css"})
	writeManifest()
	incomplete := filepath.Join(t.TempDir(), "incomplete.zip")
	if err := runPackage([]string{"--source", source, "--out", incomplete}, &output); err == nil {
		t.Fatal("missing declared artifact was accepted")
	}
	if _, err := os.Stat(incomplete); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("failed publication left an apparent archive: %v", err)
	}
}

func TestPackageMatchesTheAuthorHostRelease(t *testing.T) {
	source := t.TempDir()
	name := filepath.Join(source, distribution.ManifestName)
	recipe := `{"package":"authored","version":"1","artifacts":[{"path":"view.mjs"}],"units":[{"id":"view","profile":"browser-js","module":{"entry":"view.mjs"}}]}`
	if err := os.WriteFile(name, []byte(recipe), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "view.mjs"), []byte("export const units = []"), 0600); err != nil {
		t.Fatal(err)
	}
	author, err := browserauthor.ReadArtifact(t.Context(), source)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte("\n"+recipe+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	archive := filepath.Join(t.TempDir(), "author.zip")
	if err := runPackage([]string{"--source", source, "--out", archive}, &output); err != nil {
		t.Fatal(err)
	}
	verified, err := distribution.VerifyArchive(t.Context(), archive, nil, distribution.Limits{})
	if err != nil || verified.Release.Digest != author.Plugin().Revision() {
		t.Fatalf("archive and installed author disagree: %v, %v, %v", verified.Release.Digest, author.Release(), err)
	}
}

func TestArchiveInspectionSeparatesIntegrityTrustAndExecution(t *testing.T) {
	source := t.TempDir()
	if err := os.WriteFile(filepath.Join(source, "theme.css"), []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	manifest := distribution.Manifest{Package: "theme", Version: "1", Artifacts: []distribution.Artifact{{Path: "theme.css"}}, Units: []distribution.Unit{{ID: "theme", Profile: framehost.StaticResource, Resources: []string{"theme.css"}}}}
	data, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	input := filepath.Join(source, distribution.ManifestName)
	if err = os.WriteFile(input, data, 0600); err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(t.TempDir(), "theme.zip")
	var output bytes.Buffer
	if err = runPackage([]string{"--manifest", input, "--out", archive}, &output); err != nil {
		t.Fatal(err)
	}
	output.Reset()
	if err = runInspect([]string{archive}, &output); err != nil {
		t.Fatal(err)
	}
	var result inspection
	if err = json.Unmarshal(output.Bytes(), &result); err != nil || result.PublisherTrust != "not_assessed" || result.Execution != "not_authorized" {
		t.Fatal(result, err)
	}
	policy := filepath.Join(source, "trust.json")
	data, err = json.Marshal(publisherPolicy{Archives: []value.Digest{result.ArchiveDigest}})
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(policy, data, 0600); err != nil {
		t.Fatal(err)
	}
	output.Reset()
	if err = runVerify([]string{archive, "--policy", policy}, &output); err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(output.Bytes(), &result); err != nil || result.PublisherTrust != "pinned_archive" {
		t.Fatal(result, err)
	}
	if err = os.WriteFile(policy, []byte(`{"allowedArchiveDigests":[]}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err = runVerify([]string{archive, "--policy", policy}, &output); !errors.Is(err, distribution.ErrUntrusted) {
		t.Fatal(err)
	}
	key, signer, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signed, err := distribution.SignArchiveDigest(result.ArchiveDigest, signer)
	if err != nil {
		t.Fatal(err)
	}
	signature := filepath.Join(source, "theme.sig")
	if err := os.WriteFile(signature, signed, 0600); err != nil {
		t.Fatal(err)
	}
	public := filepath.Join(source, "publisher.pem")
	writeKey := func(key ed25519.PublicKey) {
		t.Helper()
		encoded, err := x509.MarshalPKIXPublicKey(key)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(public, pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: encoded}), 0600); err != nil {
			t.Fatal(err)
		}
	}
	writeKey(key)
	options := []string{archive, "--publisher-key", public, "--signature", signature}
	output.Reset()
	if err := runVerify(options, &output); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(output.Bytes(), &result); err != nil || result.PublisherTrust != publisherSignedArchive || result.Execution != executionNotAuthorized {
		t.Fatalf("publisher proof changed execution authority: %+v, %v", result, err)
	}
	another, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	writeKey(another)
	if err := runVerify(options, &output); !errors.Is(err, distribution.ErrUntrusted) {
		t.Fatalf("intact archive was accepted under another publisher: %v", err)
	}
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
	if err := json.Unmarshal(stderr.Bytes(), &diagnostic); err != nil || diagnostic.Version != 1 || diagnostic.Code != "invalid_request" {
		t.Fatalf("diagnostic %q: %v", stderr.String(), err)
	}
}

func TestArchiveInspectionDoesNotClaimHostBindingsOrRuntimeSupport(t *testing.T) {
	source := t.TempDir()
	if err := os.WriteFile(filepath.Join(source, "plugin"), []byte("not a runnable program\n"), 0700); err != nil {
		t.Fatal(err)
	}
	dependency := framehost.ContractRef{
		Name: "example/dependency", Version: "1", Digest: value.Hash([]byte("dependency descriptor")),
		Kind: framehost.ServiceKind, Mode: framehost.PortableMode,
	}
	manifest := distribution.Manifest{
		Package: "example.consumer", Version: "1",
		Artifacts: []distribution.Artifact{{Path: "plugin", Executable: true}},
		Units: []distribution.Unit{
			{
				ID: "consumer", Profile: framehost.LocalProcess,
				Imports:  []framehost.ImportRequirement{{Slot: "dependency", Contract: dependency}},
				Variants: []distribution.Variant{{OS: runtime.GOOS, Arch: runtime.GOARCH, Path: "plugin"}},
			},
			{ID: "external", Profile: "example.external"},
		},
	}
	var archive bytes.Buffer
	release, err := distribution.Build(t.Context(), source, manifest, &archive)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "consumer.zip")
	if err := os.WriteFile(path, archive.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	if err := runInspect([]string{path}, &output); err != nil {
		t.Fatal(err)
	}
	var result inspection
	if err := json.Unmarshal(output.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result.ReleaseDigest != release.Digest || result.Integrity != integrityVerified ||
		result.HostSupport != hostSupportNotAssessed || result.HostBinding != hostBindingNotAssessed ||
		result.Execution != executionNotAuthorized || len(result.Manifest.Units[0].Imports) != 1 {
		t.Fatalf("archive inspection implied a host decision: %+v", result)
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
			if err := command.run([]string{path, "--format", "text"}, &text); err != nil {
				t.Fatal(err)
			}
			for _, detail := range []string{
				fmt.Sprintf("archive digest: %s", result.ArchiveDigest),
				fmt.Sprintf("release digest: %s", result.ReleaseDigest),
				"integrity: verified (archive layout, manifest declarations and artifact bytes)",
				"host profile support: not_assessed",
				"host binding: not_assessed (requires installed candidates and Host planning)",
				"execution: not_authorized (no plugin code was executed)",
				"unit: external (profile: example.external)",
			} {
				if !strings.Contains(text.String(), detail) {
					t.Fatalf("report omitted %q: %s", detail, text.String())
				}
			}
		})
	}
}

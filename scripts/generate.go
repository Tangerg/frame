package main

import (
	"bytes"
	json "encoding/json/v2"
	"fmt"
	"log"
	"os"
	"path/filepath"

	"github.com/Tangerg/frame/internal/localfile"
	"github.com/Tangerg/frame/sdk/go"
	"github.com/Tangerg/frame/sdk/go/browser"
	"github.com/Tangerg/frame/sdk/go/process"
	"github.com/Tangerg/frame/sdk/go/value"
	"golang.org/x/mod/modfile"
	"golang.org/x/mod/semver"
)

//go:generate go run . ..
//go:generate node ../node_modules/prettier/bin/prettier.cjs --write ../sdk/typescript/src/node/profile.generated.json ../sdk/typescript/src/node/wire-profile.generated.json ../sdk/python/src/frame_sdk/contract-profile.generated.json ../sdk/python/src/frame_sdk/wire-profile.generated.json ../sdk/python/src/frame_sdk/identity.generated.json

func main() {
	if len(os.Args) != 2 {
		log.Fatal("usage: generate repository-root")
	}
	if err := generate(os.Args[1]); err != nil {
		log.Fatal(err)
	}
}

func generate(root string) error {
	var control, types bytes.Buffer
	if err := browser.WriteControlProtocol(&control, &types); err != nil {
		return err
	}
	profile := frame.CurrentPortableProfile()
	encodedProfile, err := json.Marshal(profile, json.Deterministic(true))
	if err != nil {
		return err
	}
	encodedWire, err := json.Marshal(process.CurrentWireProfile(), json.Deterministic(true))
	if err != nil {
		return err
	}
	version, err := sdkVersion(root)
	if err != nil {
		return err
	}
	moduleSource, err := os.ReadFile(filepath.Join(root, "go.mod"))
	if err != nil {
		return err
	}
	module, err := modfile.ParseLax("go.mod", moduleSource, nil)
	if err != nil {
		return err
	}
	if module.Module == nil || module.Go == nil {
		return fmt.Errorf("%w: go.mod must declare the module and Go version", frame.ErrInvalid)
	}
	identity, err := json.Marshal(struct {
		MaxNameBytes  int    `json:"maxNameBytes"`
		DigestPattern string `json:"digestPattern"`
	}{frame.MaxNameBytes, value.DigestPattern()}, json.Deterministic(true))
	if err != nil {
		return err
	}
	projections := []struct {
		path string
		body []byte
	}{
		{"sdk/go/browser/protocol_identity.generated.go", control.Bytes()},
		{"sdk/typescript/src/protocol.generated.ts", types.Bytes()},
		{"sdk/typescript/src/node/profile.generated.json", append(encodedProfile, '\n')},
		{"sdk/typescript/src/node/wire-profile.generated.json", append(encodedWire, '\n')},
		{"sdk/python/src/frame_sdk/contract-profile.generated.json", append(encodedProfile, '\n')},
		{"sdk/python/src/frame_sdk/wire-profile.generated.json", append(encodedWire, '\n')},
		{"sdk/python/src/frame_sdk/identity.generated.json", append(identity, '\n')},
		{"sdk/python/src/frame_sdk/_version.py", fmt.Appendf(nil, "# Generated from sdk/typescript/package.json; do not edit.\n__version__ = %q\n", version)},
		{"cmd/frame/version.generated.go", fmt.Appendf(nil,
			"// Code generated from sdk/typescript/package.json and go.mod; DO NOT EDIT.\npackage main\n\nconst artifactVersion = %q\nconst artifactGoVersion = %q\nconst artifactModule = %q\n",
			"v"+version, module.Go.Version, module.Module.Mod.Path)},
	}
	for _, projection := range projections {
		if err := localfile.WriteGenerated(filepath.Join(root, projection.path), projection.body); err != nil {
			return err
		}
	}
	return nil
}

func sdkVersion(root string) (string, error) {
	manifest, err := os.ReadFile(filepath.Join(root, "sdk/typescript/package.json"))
	if err != nil {
		return "", err
	}
	var sdk struct {
		Version string `json:"version"`
	}
	if err := json.Unmarshal(manifest, &sdk); err != nil {
		return "", err
	}
	version := "v" + sdk.Version
	if semver.Canonical(version) != version || semver.Major(version) != "v0" || semver.Prerelease(version) != "" {
		return "", fmt.Errorf("%w: sdk version must be a canonical v0 release", frame.ErrInvalid)
	}
	return sdk.Version, nil
}

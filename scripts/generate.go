package main

import (
	"bytes"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"fmt"
	"log"
	"os"
	"path/filepath"

	"github.com/Tangerg/frame"
	"github.com/Tangerg/frame/browser"
	"github.com/Tangerg/frame/internal/localfile"
	"github.com/Tangerg/frame/process"
	"github.com/Tangerg/frame/value"
)

//go:generate go run . ..

func main() {
	if len(os.Args) != 2 {
		log.Fatal("usage: generate repository-root")
	}
	if err := generate(os.Args[1]); err != nil {
		log.Fatal(err)
	}
}

func generate(root string) error {
	var types bytes.Buffer
	if err := browser.WriteTypeScript(&types); err != nil {
		return err
	}
	profile := frame.CurrentPortableProfile()
	encodedProfile, err := json.Marshal(profile, json.Deterministic(true), jsontext.WithIndent("  "))
	if err != nil {
		return err
	}
	encodedWire, err := json.Marshal(process.CurrentWireProfile(), json.Deterministic(true), jsontext.WithIndent("  "))
	if err != nil {
		return err
	}
	wire, err := os.ReadFile(filepath.Join(root, "process/wire.json"))
	if err != nil {
		return err
	}
	version, err := sdkVersion(root)
	if err != nil {
		return err
	}
	identity, err := json.Marshal(struct {
		MaxNameBytes  int    `json:"maxNameBytes"`
		DigestPattern string `json:"digestPattern"`
	}{frame.MaxNameBytes, value.DigestPattern()}, json.Deterministic(true), jsontext.WithIndent("  "))
	if err != nil {
		return err
	}
	projections := []struct {
		path string
		body []byte
	}{
		{"sdk/src/protocol.generated.ts", types.Bytes()},
		{"contract-profile.generated.json", append(encodedProfile, '\n')},
		{"process/wire-profile.generated.json", append(encodedWire, '\n')},
		{"python/frame/src/frame_sdk/profiles/contract-profile.generated.json", append(encodedProfile, '\n')},
		{"python/frame/src/frame_sdk/profiles/wire-profile.generated.json", append(encodedWire, '\n')},
		{"python/frame/src/frame_sdk/profiles/wire.json", wire},
		{"python/frame/src/frame_sdk/profiles/identity.generated.json", append(identity, '\n')},
		{"python/frame/src/frame_sdk/_version.py", fmt.Appendf(nil, "# Generated from sdk/package.json; do not edit.\n__version__ = %q\n", version)},
	}
	for _, projection := range projections {
		if err := localfile.WriteGenerated(filepath.Join(root, projection.path), projection.body); err != nil {
			return err
		}
	}
	return nil
}

func sdkVersion(root string) (string, error) {
	manifest, err := os.ReadFile(filepath.Join(root, "sdk/package.json"))
	if err != nil {
		return "", err
	}
	var sdk struct {
		Version string `json:"version"`
	}
	if err := json.Unmarshal(manifest, &sdk); err != nil {
		return "", err
	}
	if sdk.Version == "" {
		return "", fmt.Errorf("%w: sdk version is required", frame.ErrInvalid)
	}
	return sdk.Version, nil
}

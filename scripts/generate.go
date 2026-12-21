package main

import (
	"bytes"
	json "encoding/json/v2"
	"fmt"
	"log"
	"os"
	"path/filepath"

	"github.com/Tangerg/frame/internal/duplex"
	"github.com/Tangerg/frame/internal/localfile"
	"github.com/Tangerg/frame/internal/tsmodel"
	"github.com/Tangerg/frame/runtime/browser"
	"github.com/Tangerg/frame/sdk/go"
	"golang.org/x/mod/modfile"
)

//go:generate go run . ..
//go:generate node runtime-package.mjs
//go:generate node ../node_modules/prettier/bin/prettier.cjs --write ../sdk/typescript/src/node/profile.generated.json ../sdk/typescript/src/node/wire-profile.generated.json

func main() {
	if len(os.Args) != 2 {
		log.Fatal("usage: generate repository-root")
	}
	if err := generate(os.Args[1]); err != nil {
		log.Fatal(err)
	}
}

func generate(root string) error {
	var sdk, control, types bytes.Buffer
	if err := tsmodel.WriteSDK(&sdk); err != nil {
		return err
	}
	if err := browser.WriteControlProtocol(&control, &types); err != nil {
		return err
	}
	profile := frame.CurrentPortableProfile()
	encodedProfile, err := json.Marshal(profile, json.Deterministic(true))
	if err != nil {
		return err
	}
	encodedWire, err := json.Marshal(duplex.CurrentWireProfile(), json.Deterministic(true))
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
	projections := []struct {
		path string
		body []byte
	}{
		{"runtime/browser/protocol_identity.generated.go", control.Bytes()},
		{"sdk/typescript/src/author.generated.ts", sdk.Bytes()},
		{"runtime/typescript/src/protocol.generated.ts", types.Bytes()},
		{"sdk/typescript/src/node/profile.generated.json", append(encodedProfile, '\n')},
		{"sdk/typescript/src/node/wire-profile.generated.json", append(encodedWire, '\n')},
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
	err = json.Unmarshal(manifest, &sdk)
	return sdk.Version, err
}

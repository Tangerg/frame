package main

//go:generate go run .
//go:generate node ../../../node_modules/prettier/bin/prettier.cjs --write src/contracts.generated.ts

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"path/filepath"
	"reflect"

	"github.com/Tangerg/frame/browser"
	browserauthor "github.com/Tangerg/frame/examples/authoring/browser"
	"github.com/Tangerg/frame/host"
	"github.com/Tangerg/frame/internal/localfile"
)

type Dimensions struct {
	Width  uint32 `json:"width"`
	Height uint32 `json:"height"`
}

type ImageFormat struct {
	Format string `json:"format"`
}

type Inspector func(context.Context, []byte) (Dimensions, error)

func main() {
	if err := generate(); err != nil {
		log.Fatal(err)
	}
}

func generate() error {
	inspectors, err := host.NewPoint[ImageFormat, Inspector]("image.inspectors", "1")
	if err != nil {
		return err
	}
	var output bytes.Buffer
	if err := browser.WriteTypeScriptHTTP(&output, []browser.HTTPOperation{browserauthor.ActivationHTTP(), browserauthor.SealHTTP()},
		reflect.TypeFor[Dimensions](), reflect.TypeFor[ImageFormat](),
		reflect.TypeFor[browserauthor.SourceConfiguration](), reflect.TypeFor[browserauthor.Bootstrap](),
	); err != nil {
		return err
	}
	ref, err := json.Marshal(inspectors.Ref())
	if err != nil {
		return err
	}
	fmt.Fprintf(&output, "\nexport const inspectorContract = %s as const;\n", ref)
	fmt.Fprintf(&output, "\nexport const controlPath = %q;\nexport const maximumModuleBytes = %d;\n",
		browserauthor.ControlPath, browserauthor.MaxModuleBytes)
	if err := localfile.WriteGenerated("src/contracts.generated.ts", output.Bytes()); err != nil {
		return err
	}
	return browserauthor.WriteRegistrations(filepath.Join("src", browserauthor.RegistrationsFile), inspectors)
}

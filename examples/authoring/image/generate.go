package main

//go:generate go run .
//go:generate node ../../../node_modules/prettier/bin/prettier.cjs --write src/contracts.generated.ts

import (
	"bytes"
	"context"
	jsonv1 "encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"reflect"

	"github.com/Tangerg/frame/runtime/browser"
	browserauthor "github.com/Tangerg/frame/runtime/browser/author"
	"github.com/Tangerg/frame/sdk/go"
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
	inspectors, err := frame.NewPoint[ImageFormat, Inspector]("image.inspectors", "1")
	if err != nil {
		return err
	}
	var output bytes.Buffer
	if err := browser.WriteTypeScriptHTTP(&output, browserauthor.RealmOperations(),
		reflect.TypeFor[Dimensions](), reflect.TypeFor[ImageFormat](),
		reflect.TypeFor[browserauthor.SourceConfiguration](), reflect.TypeFor[browserauthor.Bootstrap](),
	); err != nil {
		return err
	}
	ref, err := jsonv1.Marshal(inspectors.Ref())
	if err != nil {
		return err
	}
	fmt.Fprintf(&output, "\nexport const inspectorContract = %s as const;\n", ref)
	fmt.Fprintf(&output, "\nexport const controlPath = %q;\nexport const maximumModuleBytes = %d;\n",
		browserauthor.ControlPath, browserauthor.MaxModuleBytes)
	if err := os.WriteFile("src/contracts.generated.ts", output.Bytes(), 0o644); err != nil {
		return err
	}
	return browserauthor.WriteRegistrations(filepath.Join("src", browserauthor.RegistrationsFile), inspectors)
}

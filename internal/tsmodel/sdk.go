package tsmodel

import (
	"fmt"
	"io"
	"reflect"
	"strings"

	"github.com/Tangerg/frame/internal/tsliteral"
	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
)

func sdkModel() (*Emitter, error) {
	return New(reflect.TypeFor[frame.ContractRef](), reflect.TypeFor[frame.ReleaseState]())
}

// UseSDK keeps author types in the graph for wire validation. Referencing
// them in a DTO alone must not cause a runtime import.
func (e *Emitter) UseSDK() error {
	sdk, err := sdkModel()
	if err != nil {
		return err
	}
	for name, author := range sdk.Types {
		if model, ok := e.Types[name]; ok && model.Source == author.Source {
			model.FromSDK = true
			e.Types[name] = model
		}
	}
	return nil
}

func (e *Emitter) TypeRef(name string) string {
	if e.Types[name].FromSDK {
		return "import(" + tsliteral.String(e.sdkModule) + ")." + name
	}
	return name
}

func WriteSDK(out io.Writer) error {
	sdk, err := sdkModel()
	if err != nil {
		return err
	}
	sdk.WriteString("// Code generated from frame/sdk/go. DO NOT EDIT.\n\n")
	fmt.Fprintf(sdk, "export const MAX_NAME_BYTES = %d;\n", frame.MaxNameBytes)
	fmt.Fprintf(sdk, "export const DIGEST_PATTERN = %s;\n", tsliteral.String(framevalue.DigestPattern()))
	fmt.Fprintf(sdk, "export const DEFAULT_LIFETIME_WORK = %d;\n", frame.DefaultLifetimeWork)
	fmt.Fprintf(sdk, "export const DEFAULT_LIFETIME_RESOURCES = %d;\n", frame.DefaultLifetimeResources)
	fmt.Fprintf(sdk, "export const MAX_CLOSE_FAILURES = %d;\n\n", frame.MaxCloseFailures)

	// Exact identity follows Go's comparable ContractRef, including fields
	// added to the reference after a TypeScript consumer was written.
	var captures, comparisons []string
	for _, field := range framevalue.Fields(reflect.TypeFor[frame.ContractRef]()) {
		key := tsliteral.String(field.Name)
		captures = append(captures, "["+key+"]: source["+key+"],")
		comparisons = append(comparisons, "left["+key+"] === right["+key+"]")
	}
	fmt.Fprintf(sdk, "export function captureContractRef(source: ContractRef): ContractRef {\n  return Object.freeze({\n    %s\n  });\n}\n\n", strings.Join(captures, "\n    "))
	fmt.Fprintf(sdk, "export function sameContract(left: ContractRef, right: ContractRef): boolean {\n  return %s;\n}\n\n", strings.Join(comparisons, " &&\n    "))
	return sdk.Finish(out)
}

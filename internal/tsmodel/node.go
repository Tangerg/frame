package tsmodel

import (
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"fmt"
	"io"
	"maps"
	"reflect"
	"slices"

	"github.com/Tangerg/frame/internal/boundedio"
	"github.com/Tangerg/frame/internal/duplex"
	"github.com/Tangerg/frame/internal/tsliteral"
	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
)

func WriteNode(out io.Writer) error {
	roots := []reflect.Type{reflect.TypeFor[frame.CapabilityDescriptor]()}
	names := map[string]string{"capability": TypeName(roots[0])}
	for _, field := range duplex.MessageFields() {
		if _, exists := names[field.Name]; exists {
			return fmt.Errorf("typescript: there are two process messages with the name %q", field.Name)
		}
		roots = append(roots, field.Type)
		names[field.Name] = TypeName(field.Type)
	}
	e, err := New(roots...)
	if err != nil {
		return err
	}
	e.sdkModule, e.jsonModule = "../index.js", "../json.js"
	e.acceptZeroDigest = true
	if err := e.UseSDK(); err != nil {
		return err
	}
	e.WriteString("// Code generated from frame/sdk/go and frame/internal/duplex. DO NOT EDIT.\n\n")
	process := duplex.CurrentWireProfile()
	if err := e.writeLiteral("profile", frame.CurrentPortableProfile()); err != nil {
		return err
	}
	if err := e.writeLiteral("wire", process.Wire); err != nil {
		return err
	}
	if err := e.writeLiteral("startup", duplex.UnitStartup()); err != nil {
		return err
	}
	fmt.Fprintf(e, "export const COMMAND_KIND = %s satisfies MethodKind;\n", tsliteral.String(string(frame.Command)))
	fmt.Fprintf(e, "export const PROCESS_PROTOCOL = %s;\n", tsliteral.String(process.Protocol.String()))
	fmt.Fprintf(e, "export const FRAME_DELIMITER = %s;\n", tsliteral.String(string(boundedio.LineDelimiter)))
	fmt.Fprintf(e, "export const MAX_REQUEST_SEQUENCE = %dn;\n", duplex.MaxRequestSequence)
	fmt.Fprintf(e, "export const WRITE_CAPACITY = %d;\n", duplex.WriteCapacity())
	fmt.Fprintf(e, "export const ACKNOWLEDGED = %s;\n\n", duplex.Acknowledged)
	if err := e.WriteWireChecks(); err != nil {
		return err
	}
	e.writeDecoders("Messages", "decodeMessage", names)
	return e.Finish(out)
}

func (e *Emitter) writeLiteral(name string, v any) error {
	// The linter refuses an object with a member named then, so the keywords of
	// JSON Schema become the entries of a Map.
	keywords := json.MarshalFunc(func(table map[string]framevalue.SchemaKeyword) ([]byte, error) {
		entries := make([][2]any, 0, len(table))
		for _, key := range slices.Sorted(maps.Keys(table)) {
			entries = append(entries, [2]any{key, table[key]})
		}
		return json.Marshal(entries)
	})
	data, err := json.Marshal(v, json.WithMarshalers(keywords), json.Deterministic(true), jsontext.EscapeForJS(true), jsontext.WithIndent("  "))
	if err != nil {
		return err
	}
	fmt.Fprintf(e, "export const %s = %s as const;\n\n", name, data)
	return nil
}

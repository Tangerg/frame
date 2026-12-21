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
	"github.com/Tangerg/frame/sdk/go/value"
)

// WriteNode uses the same message catalog as the handshake. Neither runtime
// admission nor the public declarations need a separate field list.
func WriteNode(out io.Writer) error {
	roots := []reflect.Type{reflect.TypeFor[frame.CapabilityDescriptor]()}
	names := map[string]string{"capability": TypeName(roots[0])}
	for _, field := range duplex.MessageFields() {
		if _, exists := names[field.Name]; exists {
			return fmt.Errorf("typescript projection: duplicate node message %q", field.Name)
		}
		roots = append(roots, field.Type)
		names[field.Name] = TypeName(field.Type)
	}
	e, err := New(roots...)
	if err != nil {
		return err
	}
	e.sdkModule, e.jsonModule = "../index.js", "../json.js"
	// Digest.UnmarshalText admits the zero value. Process admission then
	// reports a contract mismatch, distinct from a malformed frame.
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
	if err := e.WriteWireMatchers(); err != nil {
		return err
	}
	e.writeDecoders("Messages", "decodeMessage", "invalid process message", names)
	return e.Finish(out)
}

func (e *Emitter) writeLiteral(name string, v any) error {
	// A keyword like "then" must stay data, never a property of the interpreter.
	keywords := json.MarshalFunc(func(table map[string]value.SchemaKeyword) ([]byte, error) {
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

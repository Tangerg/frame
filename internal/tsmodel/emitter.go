// Package tsmodel projects Go wire models into TypeScript declarations.
package tsmodel

import (
	jsonv1 "encoding/json"
	"fmt"
	"io"
	"maps"
	"reflect"
	"slices"
	"strings"
	"unicode"

	"github.com/Tangerg/frame/internal/tsliteral"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
)

const (
	maxInlineLine    = 80
	EnumValuesSuffix = "Values"
)

// Emitter renders the named Go types reachable from its roots. Each
// TypeScript name must denote exactly one Go type.
type Emitter struct {
	strings.Builder
	Types                 map[string]Declaration
	valueNames            map[string]string
	sdkModule, jsonModule string
	needsNumberChecks     bool
	needsIntegerChecks    bool
	needsObjectChecks     bool
	needsArrayChecks      bool
	needsMapChecks        bool
	acceptZeroDigest      bool
}

type Declaration struct {
	Source  reflect.Type
	FromSDK bool
	framevalue.Encoding
}

func New(roots ...reflect.Type) (*Emitter, error) {
	emitter := &Emitter{
		Types: make(map[string]Declaration), valueNames: make(map[string]string),
		sdkModule: "@frame/sdk", jsonModule: "@frame/sdk/json",
	}
	for _, root := range roots {
		if err := framevalue.ValidateType(root); err != nil {
			return nil, fmt.Errorf("typescript projection: invalid wire type: %w", err)
		}
		if err := emitter.collect(root); err != nil {
			return nil, err
		}
	}
	for _, name := range slices.Sorted(maps.Keys(emitter.Types)) {
		declaration := emitter.Types[name]
		if declaration.Enum != nil {
			if err := emitter.ReserveValues("enum "+name, name+EnumValuesSuffix); err != nil {
				return nil, err
			}
		}
	}
	return emitter, nil
}

func (e *Emitter) ReserveValues(owner string, names ...string) error {
	for _, name := range names {
		if previous, exists := e.valueNames[name]; exists {
			return fmt.Errorf("typescript projection: value %s is shared by %s and %s", name, previous, owner)
		}
		e.valueNames[name] = owner
	}
	return nil
}

func (e *Emitter) collect(t reflect.Type) error {
	if t.Kind() == reflect.Pointer {
		return e.collect(t.Elem())
	}
	if t == reflect.TypeFor[jsonv1.Number]() {
		return nil
	}
	name := TypeName(t)
	if existing, found := e.Types[name]; found && t.PkgPath() != "" {
		if existing.Source != t {
			return fmt.Errorf("typescript projection: generated name %s is shared by %s and %s", name, existing.Source, t)
		}
		return nil
	}
	encoding, err := framevalue.EncodingOf(t)
	if err != nil {
		return fmt.Errorf("typescript projection: %w", err)
	}
	model := encoding.Model
	if t == model && t.Name() != "" && (t.Kind() == reflect.Slice || t.Kind() == reflect.Array || t.Kind() == reflect.Map) {
		return fmt.Errorf("typescript projection: unsupported named collection %s", t)
	}
	if t.PkgPath() != "" {
		e.Types[name] = Declaration{Source: t, Encoding: encoding}
	}
	switch model.Kind() {
	case reflect.Slice, reflect.Array, reflect.Map:
		return e.collect(model.Elem())
	case reflect.Struct:
		for _, field := range framevalue.Fields(model) {
			if err := e.collect(field.Type); err != nil {
				return err
			}
		}
	}
	return nil
}

func TypeName(t reflect.Type) string {
	name := t.Name()
	if strings.ContainsRune(name, '[') {
		name = strings.Map(func(r rune) rune {
			if r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r) {
				return r
			}
			return '_'
		}, name)
		name = strings.TrimRight(name, "_")
	}
	// Names must work in both module declarations and bare type references.
	// Type operators cannot be references even when their declarations parse.
	switch name {
	case "any", "as", "await", "bigint", "boolean", "break", "case", "catch", "class", "const", "continue",
		"debugger", "default", "delete", "do", "else", "enum", "export", "extends", "false", "finally", "for", "function",
		"if", "implements", "import", "in", "infer", "instanceof", "interface", "keyof", "let", "never", "new", "null", "number", "object",
		"package", "private", "protected", "public", "readonly", "return", "static", "string", "super", "switch", "symbol",
		"this", "throw", "true", "try", "typeof", "undefined", "unique", "unknown", "var", "void", "while", "with", "yield":
		return name + "_"
	default:
		return name
	}
}

func (e *Emitter) Render(t reflect.Type) (string, error) {
	if t.Kind() == reflect.Pointer {
		return e.Render(t.Elem())
	}
	if t == reflect.TypeFor[jsonv1.Number]() {
		return "import(" + tsliteral.String(e.jsonModule) + ").JSONNumber", nil
	}
	if t.Name() != "" && t.PkgPath() != "" {
		return e.TypeRef(TypeName(t)), nil
	}
	return e.renderModel(t)
}

func (e *Emitter) renderModel(t reflect.Type) (string, error) {
	if t == reflect.TypeFor[jsonv1.Number]() {
		return e.Render(t)
	}
	switch t.Kind() {
	case reflect.Interface:
		return "unknown", nil
	case reflect.String:
		return "string", nil
	case reflect.Bool:
		return "boolean", nil
	case reflect.Int8, reflect.Uint8, reflect.Int16, reflect.Uint16, reflect.Int32, reflect.Uint32:
		return "number", nil
	case reflect.Int, reflect.Uint, reflect.Int64, reflect.Uint64:
		return e.Render(reflect.TypeFor[jsonv1.Number]())
	case reflect.Map:
		element, err := e.Render(t.Elem())
		return "Readonly<Record<string, " + element + ">>", err
	case reflect.Slice, reflect.Array:
		element, err := e.Render(t.Elem())
		if strings.HasPrefix(element, "readonly ") || strings.Contains(element, " | ") {
			element = "(" + element + ")"
		}
		return "readonly " + element + "[]", err
	default:
		return "", fmt.Errorf("typescript projection: unsupported protocol type %s", t)
	}
}

func (e *Emitter) Finish(out io.Writer) error {
	for _, name := range slices.Sorted(maps.Keys(e.Types)) {
		if e.Types[name].FromSDK {
			continue
		}
		if err := e.writeDeclaration(name, e.Types[name]); err != nil {
			return err
		}
	}
	_, err := io.WriteString(out, strings.TrimRight(e.String(), "\n")+"\n")
	return err
}

// writeEnum emits the runtime values of an enum and derives its type from
// them, so TypeScript code checks membership against the same Go-owned list.
func (e *Emitter) writeEnum(name string, values []string) {
	quoted := tsliteral.Strings(values)
	list := name + EnumValuesSuffix
	if declaration := fmt.Sprintf("export const %s = Object.freeze([%s] as const);", list, strings.Join(quoted, ", ")); len(declaration) <= maxInlineLine {
		e.WriteString(declaration + "\n")
	} else {
		fmt.Fprintf(e, "export const %s = Object.freeze([\n  %s,\n] as const);\n", list, strings.Join(quoted, ",\n  "))
	}
	if declaration := fmt.Sprintf("export type %s = (typeof %s)[number];", name, list); len(declaration) <= maxInlineLine {
		e.WriteString(declaration + "\n\n")
	} else {
		fmt.Fprintf(e, "export type %s =\n  (typeof %s)[number];\n\n", name, list)
	}
}

func (e *Emitter) writeDeclaration(name string, declaration Declaration) error {
	if declaration.Enum != nil {
		e.writeEnum(name, declaration.Enum)
		return nil
	}
	t := declaration.Model
	if t.Kind() != reflect.Struct {
		spelling, err := e.renderModel(t)
		if err != nil {
			return err
		}
		fmt.Fprintf(e, "export type %s = %s;\n\n", name, spelling)
		return nil
	}
	fmt.Fprintf(e, "export interface %s {\n", name)
	for _, field := range framevalue.Fields(t) {
		spelling, err := e.Render(field.Type)
		if err != nil {
			return err
		}
		marker := ""
		if field.Optional {
			marker = "?"
		}
		fmt.Fprintf(e, "  readonly %s%s: %s;\n", tsliteral.PropertyKey(field.Name), marker, spelling)
	}
	e.WriteString("}\n\n")
	return nil
}

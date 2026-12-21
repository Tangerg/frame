package browser

import (
	jsonv1 "encoding/json"
	"fmt"
	"maps"
	"math/big"
	"reflect"
	"slices"
	"strings"

	"github.com/Tangerg/frame/internal/tsliteral"
	"github.com/Tangerg/frame/internal/tsmodel"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
)

// Typed captures and response admission use the same Go declarations. A JSON
// round trip cannot establish a protocol type or settle an operation by itself.
func (e *typeScriptEmitter) writeProtocolDecoders() error {
	if err := e.ReserveValues("control decoders", "wireValues", "decodeProtocolValue", "controlOutputs", "decodeControlOutput", "isControlProblem"); err != nil {
		return err
	}
	if err := e.writeWireMatchers(); err != nil {
		return err
	}
	e.writeValueDecoders("ProtocolValues", "decodeProtocolValue", "invalid protocol value")
	e.WriteString("const controlOutputs = {\n")
	for _, method := range controlMethods {
		check := "value === null"
		if method.output.goType != nil {
			var err error
			check, err = e.validateWireType(method.output.goType, "value")
			if err != nil {
				return err
			}
		}
		fmt.Fprintf(e, "  %s: (value: unknown) => %s,\n", tsliteral.ComputedKey(string(method.name)), check)
	}
	e.WriteString(`} as const;

export function decodeControlOutput<K extends keyof ControlOutputs>(method: K, value: unknown): ControlOutputs[K] {
  if (!Object.hasOwn(controlOutputs, method) || !controlOutputs[method](value))
    throw new TypeError("invalid control response");
  return (value === null ? undefined : value) as ControlOutputs[K];
}

export function isControlProblem(value: unknown): value is HTTPProblem & { code: (typeof CONTROL_ERROR_CODES)[number] } {
  return matchesWireHTTPProblem(value) &&
    CONTROL_ERROR_CODES.includes(value.code as (typeof CONTROL_ERROR_CODES)[number]);
}

`)
	return nil
}

func (e *typeScriptEmitter) writeValueDecoders(typeName, decoder, problem string) {
	e.WriteString("const wireValues = {\n")
	for _, name := range slices.Sorted(maps.Keys(e.Types)) {
		fmt.Fprintf(e, "  %s: matchesWire%s,\n", tsliteral.ComputedKey(name), name)
	}
	fmt.Fprintf(e, `} as const;

export type %[1]s = {
  [K in keyof typeof wireValues]: (typeof wireValues)[K] extends (value: unknown) => value is infer T ? T : never;
};

export function %[2]s<K extends keyof %[1]s>(name: K, value: unknown): %[1]s[K] {
  if (!Object.hasOwn(wireValues, name) || !wireValues[name](value))
    throw new TypeError(%[3]s);
  return value as %[1]s[K];
}

`, typeName, decoder, tsliteral.String(problem))
}

func (e *typeScriptEmitter) writeWireMatchers() error {
	var matchers strings.Builder
	var imports []string
	for _, name := range slices.Sorted(maps.Keys(e.Types)) {
		if err := e.ReserveValues("wire matcher "+name, "matchesWire"+name); err != nil {
			return err
		}
		declaration := e.Types[name]
		if declaration.Source == reflect.TypeFor[framevalue.Digest]() {
			imports = append(imports, "validDigest as matchesWire"+name)
			continue
		}
		if declaration.FromSDK && declaration.Enum != nil {
			imports = append(imports, name+tsmodel.EnumValuesSuffix)
		}
		if declaration.Model.Kind() == reflect.Struct {
			matcher, err := e.wireObjectMatcher(declaration.Model)
			if err != nil {
				return err
			}
			fmt.Fprintf(&matchers, "const matchesWire%s: (value: unknown) => value is %s = %s;\n\n", name, e.TypeRef(name), matcher)
			continue
		}
		check, err := e.validateWireModel(declaration.Source, declaration.Model, "value")
		if err != nil {
			return err
		}
		fmt.Fprintf(&matchers, "function matchesWire%s(value: unknown): value is %s {\n  return %s;\n}\n\n", name, e.TypeRef(name), check)
	}
	if len(imports) > 0 {
		fmt.Fprintf(e, "import { %s } from \"@frame/sdk\";\n\n", strings.Join(imports, ", "))
	}
	if e.needsIntegerChecks {
		if err := e.ReserveValues("integer validation", "isJSONNumber", "isJSONInteger", "compareJSONNumbers", "wireInteger"); err != nil {
			return err
		}
		e.WriteString(`import { isJSONNumber, isJSONInteger, compareJSONNumbers } from "@frame/sdk/json";

function wireInteger(value: unknown, minimum: bigint, maximum: bigint): boolean {
  return isJSONNumber(value) && isJSONInteger(value) &&
    compareJSONNumbers(value, minimum) >= 0 && compareJSONNumbers(value, maximum) <= 0;
}

`)
	} else if e.needsNumberChecks {
		if err := e.ReserveValues("number validation", "isJSONNumber"); err != nil {
			return err
		}
		e.WriteString("import { isJSONNumber } from \"@frame/sdk/json\";\n\n")
	}
	if e.needsObjectChecks {
		if err := e.ReserveValues("wire validation", "wireObject"); err != nil {
			return err
		}
		e.WriteString(`function wireObject<T>(fields: readonly [name: string, matches: (member: unknown) => boolean, optional?: "optional"][]): (value: unknown) => value is T {
  const names = new Set(fields.map(([name]) => name));
  return (value: unknown): value is T => {
    if (value === null || typeof value !== "object" || Array.isArray(value)) return false;
    if (!Object.keys(value).every((name) => names.has(name))) return false;
    const record = value as Record<string, unknown>;
    return fields.every(([name, matches, optional]) =>
      Object.hasOwn(record, name) ? matches(record[name]) : optional === "optional");
  };
}

`)
	}
	if e.needsArrayChecks {
		if err := e.ReserveValues("wire validation", "wireArray"); err != nil {
			return err
		}
		e.WriteString(`function wireArray(value: unknown, matches: (item: unknown) => boolean): value is readonly unknown[] {
  if (!Array.isArray(value)) return false;
  for (let index = 0; index < value.length; index++) {
    if (!Object.hasOwn(value, index) || !matches(value[index])) return false;
  }
  return true;
}

`)
	}
	e.WriteString(matchers.String())
	return nil
}

func (e *typeScriptEmitter) validateWireType(t reflect.Type, value string) (string, error) {
	if t.Kind() == reflect.Pointer {
		return e.validateWireType(t.Elem(), value)
	}
	if t == reflect.TypeFor[jsonv1.Number]() {
		e.needsNumberChecks = true
		return "isJSONNumber(" + value + ")", nil
	}
	if t.PkgPath() != "" && t.Name() != "" {
		return "matchesWire" + tsmodel.TypeName(t) + "(" + value + ")", nil
	}
	return e.validateWireModel(t, t, value)
}

func (e *typeScriptEmitter) validateWireModel(source, model reflect.Type, value string) (string, error) {
	name := tsmodel.TypeName(source)
	if declaration, exists := e.Types[name]; exists && declaration.Enum != nil {
		return fmt.Sprintf("typeof %s === \"string\" && %s%s.includes(%s as %s)", value, name, tsmodel.EnumValuesSuffix, value, e.TypeRef(name)), nil
	}
	if model == reflect.TypeFor[jsonv1.Number]() {
		e.needsNumberChecks = true
		return "isJSONNumber(" + value + ")", nil
	}
	switch model.Kind() {
	case reflect.Int8, reflect.Uint8, reflect.Int16, reflect.Uint16, reflect.Int32, reflect.Uint32,
		reflect.Int, reflect.Uint, reflect.Int64, reflect.Uint64:
		minimum, maximum := integerBounds(model)
		if model.Kind() != reflect.Int && model.Kind() != reflect.Uint && model.Bits() <= javaScriptExactIntegerBits {
			return fmt.Sprintf("typeof %s === \"number\" && Number.isInteger(%s) && %s >= %s && %s <= %s", value, value, value, minimum, value, maximum), nil
		}
		e.needsIntegerChecks = true
		return fmt.Sprintf("wireInteger(%s, %sn, %sn)", value, minimum, maximum), nil
	case reflect.String:
		return "typeof " + value + " === \"string\"", nil
	case reflect.Bool:
		return "typeof " + value + " === \"boolean\"", nil
	case reflect.Interface:
		return value + " !== undefined", nil
	case reflect.Slice, reflect.Array:
		e.needsArrayChecks = true
		item, err := e.validateWireType(model.Elem(), "item")
		if err != nil {
			return "", err
		}
		check := "wireArray(" + value + ", (item: unknown) => " + item + ")"
		if model.Kind() == reflect.Array {
			check += fmt.Sprintf(" && %s.length === %d", value, model.Len())
		}
		return check, nil
	case reflect.Struct:
		matcher, err := e.wireObjectMatcher(model)
		return matcher + "(" + value + ")", err
	default:
		return "", fmt.Errorf("browser: unsupported response model %s", model)
	}
}

func (e *typeScriptEmitter) wireObjectMatcher(model reflect.Type) (string, error) {
	e.needsObjectChecks = true
	var fields strings.Builder
	fields.WriteString("wireObject([")
	for _, field := range framevalue.Fields(model) {
		check, err := e.validateWireType(field.Type, "member")
		if err != nil {
			return "", err
		}
		optional := ""
		if field.Optional {
			optional = `, "optional"`
		}
		fmt.Fprintf(&fields, "\n  [%s, (member) => %s%s],", tsliteral.String(field.Name), check, optional)
	}
	fields.WriteString("\n])")
	return fields.String(), nil
}

// javaScriptExactIntegerBits is the widest machine integer every value of which
// a JavaScript number represents exactly; wider integers need bigint checks.
const javaScriptExactIntegerBits = 53

func integerBounds(model reflect.Type) (string, string) {
	limit := new(big.Int).Lsh(big.NewInt(1), uint(model.Bits()))
	minimum := new(big.Int)
	if model.Kind() >= reflect.Int && model.Kind() <= reflect.Int64 {
		limit.Rsh(limit, 1)
		minimum.Neg(limit)
	}
	maximum := new(big.Int).Sub(limit, big.NewInt(1))
	return minimum.String(), maximum.String()
}

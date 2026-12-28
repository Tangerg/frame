package tsmodel

import (
	jsonv1 "encoding/json"
	"fmt"
	"maps"
	"math/big"
	"reflect"
	"slices"
	"strings"

	"github.com/Tangerg/frame/internal/tsliteral"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
)

// A generated check returns true, or a text that follows the name of the value,
// such as "/members/0 is not a string".
const wireCheckType = "type WireCheck = (value: unknown) => true | string;\n\n"

var wireHelpers = []struct {
	name, source string
	jsonImports  []string
}{
	{name: "isJSONNumber", jsonImports: []string{"isJSONNumber"}},
	{
		name:        "wireInteger",
		jsonImports: []string{"compareJSONNumbers", "isJSONInteger", "isJSONNumber"},
		source: `
function wireInteger(value: unknown, minimum: bigint, maximum: bigint): true | string {
  return isJSONNumber(value) && isJSONInteger(value) &&
    compareJSONNumbers(value, minimum) >= 0 && compareJSONNumbers(value, maximum) <= 0 ||
    " is not an integer from " + minimum + " to " + maximum;
}
`,
	},
	{
		name: "wireObject",
		source: `
function wireObject(fields: readonly [name: string, check: WireCheck, optional?: "optional"][]): WireCheck {
  const names = new Set(fields.map(([name]) => name));
  return (value) => {
    if (value === null || typeof value !== "object" || Array.isArray(value)) return " is not an object";
    const unknown = Object.keys(value).find((name) => !names.has(name));
    if (unknown !== undefined) return "/" + unknown + " is not known";
    const record = value as Record<string, unknown>;
    for (const [name, check, optional] of fields) {
      const member = Object.hasOwn(record, name) ? record[name] : undefined;
      const result = member !== undefined ? check(member) : optional === "optional" || " is missing";
      if (result !== true) return "/" + name + result;
    }
    return true;
  };
}
`,
	},
	{
		name: "wireArray",
		source: `
function wireArray(value: unknown, check: WireCheck, length?: number): true | string {
  if (!Array.isArray(value)) return " is not an array";
  if (length !== undefined && value.length !== length) return " does not have " + length + " items";
  for (let index = 0; index < value.length; index++) {
    const result = check(value[index]);
    if (result !== true) return "/" + index + result;
  }
  return true;
}
`,
	},
	{
		name:        "wireMap",
		jsonImports: []string{"isJSONObject"},
		source: `
function wireMap(value: unknown, check: WireCheck): true | string {
  if (!isJSONObject(value)) return " is not an object";
  for (const key of Object.keys(value)) {
    const result = check(value[key]);
    if (result !== true) return "/" + key + result;
  }
  return true;
}
`,
	},
}

func (e *Emitter) callHelper(name string, arguments ...string) string {
	e.usedHelpers[name] = true
	return name + "(" + strings.Join(arguments, ", ") + ")"
}

func (e *Emitter) WriteValueDecoders(typeName, decoder string) {
	names := make(map[string]string, len(e.Types))
	for name := range e.Types {
		names[name] = name
	}
	e.writeDecoders(typeName, decoder, names)
}

func (e *Emitter) writeDecoders(typeName, decoder string, names map[string]string) {
	fmt.Fprintf(e, "export interface %s {\n", typeName)
	for _, name := range slices.Sorted(maps.Keys(names)) {
		fmt.Fprintf(e, "  readonly %s: %s;\n", tsliteral.PropertyKey(name), e.TypeRef(names[name]))
	}
	fmt.Fprintf(e, "}\n\nconst wireChecks: Readonly<Record<keyof %s, WireCheck>> = {\n", typeName)
	for _, name := range slices.Sorted(maps.Keys(names)) {
		fmt.Fprintf(e, "  %s: %s,\n", tsliteral.ComputedKey(name), CheckName(names[name]))
	}
	fmt.Fprintf(e, `};

export function %[2]s<K extends keyof %[1]s>(name: K, value: unknown): %[1]s[K] {
  const result = wireChecks[name](value);
  if (result !== true) throw new TypeError(name + result);
  return value as %[1]s[K];
}

`, typeName, decoder)
}

// CheckName cannot be the name of an enum list, which has another suffix.
func CheckName(typeName string) string { return typeName + "Check" }

// WriteWireChecks writes the checks of all types, and the helpers that these and
// the results of earlier CheckOf calls need.
func (e *Emitter) WriteWireChecks() error {
	var checks strings.Builder
	var sdkImports []string
	for _, name := range slices.Sorted(maps.Keys(e.Types)) {
		declaration := e.Types[name]
		if declaration.Source == reflect.TypeFor[framevalue.Digest]() {
			sdkImports = append(sdkImports, "validDigest")
		}
		if declaration.FromSDK && declaration.Enum != nil {
			sdkImports = append(sdkImports, name+EnumValuesSuffix)
		}
		if declaration.Model.Kind() == reflect.Struct {
			check, err := e.objectCheck(declaration.Model)
			if err != nil {
				return err
			}
			fmt.Fprintf(&checks, "const %s = %s;\n\n", CheckName(name), check)
			continue
		}
		check, err := e.checkOfDeclaration(name, declaration)
		if err != nil {
			return err
		}
		fmt.Fprintf(&checks, "function %s(value: unknown): true | string {\n  return %s;\n}\n\n", CheckName(name), check)
	}
	if len(sdkImports) > 0 {
		fmt.Fprintf(e, "import { %s } from %s;\n\n", strings.Join(sdkImports, ", "), tsliteral.String(e.sdkModule))
	}
	jsonImports := make(map[string]bool)
	var helpers strings.Builder
	for _, helper := range wireHelpers {
		if !e.usedHelpers[helper.name] {
			continue
		}
		for _, name := range helper.jsonImports {
			jsonImports[name] = true
		}
		helpers.WriteString(strings.TrimPrefix(helper.source, "\n"))
		if helper.source != "" {
			helpers.WriteString("\n")
		}
	}
	if len(jsonImports) > 0 {
		names := strings.Join(slices.Sorted(maps.Keys(jsonImports)), ", ")
		fmt.Fprintf(e, "import { %s } from %s;\n\n", names, tsliteral.String(e.jsonModule))
	}
	e.WriteString(wireCheckType)
	e.WriteString(helpers.String())
	e.WriteString(checks.String())
	return nil
}

// CheckOf returns a TypeScript expression that checks the given expression.
func (e *Emitter) CheckOf(t reflect.Type, value string) (string, error) {
	if t.Kind() == reflect.Pointer {
		return e.CheckOf(t.Elem(), value)
	}
	if t.PkgPath() != "" && t.Name() != "" && t != reflect.TypeFor[jsonv1.Number]() {
		return CheckName(TypeName(t)) + "(" + value + ")", nil
	}
	return e.checkOfModel(t, value)
}

func (e *Emitter) checkOfDeclaration(name string, declaration Declaration) (string, error) {
	switch {
	case declaration.Source == reflect.TypeFor[framevalue.Digest]():
		zero := ""
		if e.acceptZeroDigest {
			zero = "value === " + tsliteral.String(framevalue.Digest{}.String()) + " || "
		}
		return zero + `validDigest(value) || " is not a digest"`, nil
	case declaration.Enum != nil:
		list := name + EnumValuesSuffix
		return fmt.Sprintf(`%[1]s.includes(value as %[2]s) || " is not one of " + %[1]s.join(", ")`, list, e.TypeRef(name)), nil
	default:
		return e.checkOfModel(declaration.Model, "value")
	}
}

func (e *Emitter) checkOfModel(model reflect.Type, value string) (string, error) {
	if model == reflect.TypeFor[jsonv1.Number]() {
		return e.callHelper("isJSONNumber", value) + ` || " is not a number"`, nil
	}
	switch model.Kind() {
	case reflect.Int8, reflect.Uint8, reflect.Int16, reflect.Uint16, reflect.Int32, reflect.Uint32,
		reflect.Int, reflect.Uint, reflect.Int64, reflect.Uint64:
		minimum, maximum := integerBounds(model)
		if model.Kind() != reflect.Int && model.Kind() != reflect.Uint && model.Bits() <= javaScriptExactIntegerBits {
			return fmt.Sprintf(`typeof %[1]s === "number" && Number.isInteger(%[1]s) && %[1]s >= %[2]s && %[1]s <= %[3]s || " is not an integer from %[2]s to %[3]s"`, value, minimum, maximum), nil
		}
		return e.callHelper("wireInteger", value, minimum+"n", maximum+"n"), nil
	case reflect.String:
		return "typeof " + value + ` === "string" || " is not a string"`, nil
	case reflect.Bool:
		return "typeof " + value + ` === "boolean" || " is not a boolean"`, nil
	case reflect.Interface:
		return value + ` !== undefined || " is undefined"`, nil
	case reflect.Map, reflect.Slice, reflect.Array:
		item, err := e.CheckOf(model.Elem(), "item")
		if err != nil {
			return "", err
		}
		arguments := []string{value, "(item) => " + item}
		if model.Kind() == reflect.Map {
			return e.callHelper("wireMap", arguments...), nil
		}
		if model.Kind() == reflect.Array {
			arguments = append(arguments, fmt.Sprint(model.Len()))
		}
		return e.callHelper("wireArray", arguments...), nil
	case reflect.Struct:
		check, err := e.objectCheck(model)
		return check + "(" + value + ")", err
	default:
		return "", fmt.Errorf("typescript: a value of type %s cannot be checked", model)
	}
}

func (e *Emitter) objectCheck(model reflect.Type) (string, error) {
	var fields strings.Builder
	for _, field := range framevalue.Fields(model) {
		check, err := e.CheckOf(field.Type, "member")
		if err != nil {
			return "", err
		}
		optional := ""
		if field.Optional {
			optional = `, "optional"`
		}
		fmt.Fprintf(&fields, "\n  [%s, (member) => %s%s],", tsliteral.String(field.Name), check, optional)
	}
	return e.callHelper("wireObject", "["+fields.String()+"\n]"), nil
}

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

package browser

import (
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"math"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/sdk/go/value"
)

type projectionWireFields struct {
	ID      string        `json:"job-id"`
	Count   int           `json:"count,omitzero"`
	Ignored chan struct{} `json:"-"`
	private func()        //nolint:unused // The projection test asserts that this unexported field never reaches the wire.
}

type recursiveProjection struct {
	Children []recursiveProjection `json:"children,omitempty"`
	Parent   *recursiveProjection  `json:"parent,omitempty"`
}

type unsupportedNames []string
type unsupportedGroups map[string]string

type escapedWireValue string

func (escapedWireValue) JSONSchemaEnum() []string { return []string{"\a", "\U000e0001"} }

type escapedWireFields struct {
	Bell     escapedWireValue `json:"\a"`
	NonASCII string           `json:"\U000e0001"`
}

func TestTypeScriptProjectionPreservesEscapedFieldAndEnumValues(t *testing.T) {
	var out strings.Builder
	testcheck.NoError(t, WriteTypeScriptTypes(&out, reflect.TypeFor[escapedWireFields]()))
	checkTypeScriptConsumer(t, out.String(), `import { escapedWireValueValues, type escapedWireFields } from "./types.generated.js";
const wire: escapedWireFields = {"\u0007": "\u{e0001}", "\u{e0001}": "text"};
const values: readonly ["\u0007", "\u{e0001}"] = escapedWireValueValues;
void [wire, values];
`)
}

func TestTypeScriptProjectionUsesJSONFieldOwnership(t *testing.T) {
	var out strings.Builder
	testcheck.NoError(t, WriteTypeScriptTypes(&out, reflect.TypeFor[projectionWireFields]()))
	for _, field := range []string{`readonly "job-id": string;`, `readonly count?: import("@frame/sdk/json").JSONNumber;`} {
		if !strings.Contains(out.String(), field) {
			t.Fatalf("missing field %q in %s", field, out.String())
		}
	}
	if strings.Contains(out.String(), "Ignored") || strings.Contains(out.String(), "private") {
		t.Fatalf("non-wire fields entered the projection: %s", out.String())
	}
}

func TestTypeScriptProjectionKeepsRecursiveStructReferences(t *testing.T) {
	var out strings.Builder
	testcheck.NoError(t, WriteTypeScriptTypes(&out, reflect.TypeFor[recursiveProjection]()))
	if strings.Count(out.String(), "export interface recursiveProjection {") != 1 {
		t.Fatalf("recursive owner was not emitted once: %s", out.String())
	}
	for _, field := range []string{
		"readonly children?: readonly recursiveProjection[];",
		"readonly parent?: recursiveProjection;",
	} {
		if !strings.Contains(out.String(), field) {
			t.Fatalf("missing recursive field %q in %s", field, out.String())
		}
	}
}

func TestTypeScriptProjectionRejectsInvalidOrUnsupportedRoots(t *testing.T) {
	for _, root := range []reflect.Type{
		nil,
		reflect.TypeFor[func()](),
		reflect.TypeFor[map[int]string](),
		reflect.TypeFor[unsupportedNames](),
		reflect.TypeFor[unsupportedGroups](),
	} {
		var out strings.Builder
		if err := WriteTypeScriptTypes(&out, root); err == nil {
			t.Fatalf("admitted projection root %v: %s", root, out.String())
		}
		if out.Len() != 0 {
			t.Fatalf("refused root %v published partial output: %s", root, out.String())
		}
	}
}

type nestedWireDTO struct {
	Rows    [][]string `json:"rows"`
	Content string     `json:"content"`
	Title   *string    `json:"title"`
}

type modeledWireCode struct {
	PrivateValue string `json:"privateValue"`
}

func (modeledWireCode) JSONSchemaModel() any           { return "" }
func (c modeledWireCode) MarshalJSON() ([]byte, error) { return json.Marshal(c.PrivateValue) }
func (c *modeledWireCode) UnmarshalJSON(raw []byte) error {
	return json.Unmarshal(raw, &c.PrivateValue)
}

type modeledWireDTO struct {
	Code    modeledWireCode `json:"code"`
	Number  value.Number    `json:"number"`
	Payload jsontext.Value  `json:"payload"`
}

type nilWireModel struct{ modeledWireCode }
type recursiveWireModel struct{ modeledWireCode }
type numericWireEnum int

func (nilWireModel) JSONSchemaModel() any        { return nil }
func (recursiveWireModel) JSONSchemaModel() any  { return recursiveWireModel{} }
func (numericWireEnum) JSONSchemaEnum() []string { return []string{"one"} }

func TestTypeScriptProjectionRejectsInvalidModelsWithoutPublishing(t *testing.T) {
	for _, root := range []reflect.Type{
		reflect.TypeFor[nilWireModel](),
		reflect.TypeFor[recursiveWireModel](),
		reflect.TypeFor[numericWireEnum](),
	} {
		var out strings.Builder
		err := WriteTypeScriptTypes(&out, root)
		if err == nil || out.Len() != 0 {
			t.Fatalf("invalid model %s published a projection: %s, %v", root, out.String(), err)
		}
	}
}

type nullableWireJSON struct{ raw jsontext.Value }

func (nullableWireJSON) JSONSchemaModel() any           { return jsontext.Value{} }
func (v nullableWireJSON) MarshalJSON() ([]byte, error) { return v.raw, nil }
func (v *nullableWireJSON) UnmarshalJSON(raw []byte) error {
	v.raw = append(v.raw[:0], raw...)
	return nil
}

func TestGeneratedTypeScriptConsumerPreservesCodecAndNullContracts(t *testing.T) {
	var nested nestedWireDTO
	testcheck.NoError(t, value.DecodeValue([]byte(`{"rows":[["cell"]],"content":"text","title":"title"}`), &nested, "request"))
	testcheck.Error(t, value.DecodeValue([]byte(`{"rows":[],"content":"text","title":null}`), &nested, "request"), "required pointer accepted null")
	var modeled modeledWireDTO
	testcheck.NoError(t, value.DecodeValue([]byte(`{"code":"accepted","number":1.000000000000000000001e400,"payload":null}`), &modeled, "request"))
	var opaque nullableWireJSON
	for _, wire := range []string{`"text"`, `42`, `[]`, `{}`, `null`} {
		if err := value.DecodeValue([]byte(wire), &opaque, "payload"); err != nil {
			t.Fatalf("opaque codec rejected %s: %v", wire, err)
		}
	}
	var out strings.Builder
	testcheck.NoError(t, WriteTypeScriptTypes(&out, reflect.TypeFor[nestedWireDTO](), reflect.TypeFor[modeledWireDTO](), reflect.TypeFor[nullableWireJSON]()))
	checkTypeScriptConsumer(t, out.String(), `import type { nestedWireDTO, modeledWireDTO, nullableWireJSON } from "./types.generated.js";
const required: nestedWireDTO = {rows: [["cell"]], content: "text", title: "title"};
const modeled: modeledWireDTO = {code: "code", number: 9007199254740993n, payload: null};
const opaqueValues: nullableWireJSON[] = ["text", 42, [], {}, null];
// @ts-expect-error Rows contain arrays of strings.
const flatRows: nestedWireDTO = {...required, rows: ["cell"]};
// @ts-expect-error A required pointer cannot encode absence as null.
const nullTitle: nestedWireDTO = {...required, title: null};
// @ts-expect-error The codec's internal storage is not its JSON representation.
const privateCode: modeledWireDTO = {...modeled, code: {privateValue: "code"}};
// @ts-expect-error The numeric codec does not encode its private Go structure.
const privateNumber: modeledWireDTO = {...modeled, number: {document: "1"}};
void [required, modeled, opaqueValues, flatRows, nullTitle, privateCode, privateNumber];
`)
}

// sdkSourceResolution lets Node run the SDK's TypeScript sources directly.
// They import their siblings by the .js names the published build emits, which
// tsc maps to sources but Node's type stripping does not.
const sdkSourceResolution = `
registerHooks({
  resolve(specifier, context, nextResolve) {
    if (specifier.startsWith("./") && specifier.endsWith(".js") && context.parentURL?.endsWith(".ts")) {
      return nextResolve(specifier.slice(0, -".js".length) + ".ts", context);
    }
    return nextResolve(specifier, context);
  },
});
`

func checkTypeScriptConsumer(t *testing.T, generated, consumer string) {
	t.Helper()
	directory := t.TempDir()
	for name, source := range map[string]string{"types.generated.ts": generated, "consumer.ts": consumer} {
		testcheck.NoError(t, os.WriteFile(filepath.Join(directory, name), []byte(source), 0600))
	}
	root, err := filepath.Abs("../../..")
	testcheck.NoError(t, err)
	config := struct {
		CompilerOptions struct {
			Strict bool                `json:"strict"`
			NoEmit bool                `json:"noEmit"`
			Target string              `json:"target"`
			Module string              `json:"module"`
			Paths  map[string][]string `json:"paths"`
		} `json:"compilerOptions"`
		Files []string `json:"files"`
	}{Files: []string{"consumer.ts"}}
	config.CompilerOptions.Strict = true
	config.CompilerOptions.NoEmit = true
	config.CompilerOptions.Target = "ES2024"
	config.CompilerOptions.Module = "NodeNext"
	config.CompilerOptions.Paths = map[string][]string{"@frame/sdk/json": {filepath.Join(root, "sdk", "typescript", "src", "json.ts")}}
	data, err := json.Marshal(config)
	testcheck.NoError(t, err)
	path := filepath.Join(directory, "tsconfig.json")
	testcheck.NoError(t, os.WriteFile(path, data, 0600))
	command := exec.CommandContext(t.Context(), filepath.Join(root, "node_modules", ".bin", "tsc"), "-p", path)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("generated TypeScript consumer: %s\n%v\n%s", output, err, generated)
	}
}

type integerWireDTO struct {
	Signed         int64  `json:"signed"`
	Unsigned       uint64 `json:"unsigned"`
	Native         int    `json:"native"`
	NativeUnsigned uint   `json:"nativeUnsigned"`
	Small          int32  `json:"small"`
	SmallUnsigned  uint32 `json:"smallUnsigned"`
}

func TestTypeScriptIntegerProjectionPreservesWideAndSafeValues(t *testing.T) {
	var out strings.Builder
	testcheck.NoError(t, WriteTypeScriptTypes(&out, reflect.TypeFor[integerWireDTO]()))
	checkTypeScriptConsumer(t, out.String(), `import type { integerWireDTO } from "./types.generated.js";
import { ExactNumber } from "@frame/sdk/json";
const wide: integerWireDTO = {signed: -9223372036854775808n, unsigned: 18446744073709551615n, native: 9007199254740993n, nativeUnsigned: 9007199254740993n, small: -2147483648, smallUnsigned: 4294967295};
const safe: integerWireDTO = {...wide, signed: 42, unsigned: 42, native: 42, nativeUnsigned: 42};
const exponent: integerWireDTO = {...wide, signed: new ExactNumber("9007199254740993.0")};
// @ts-expect-error Wide integers remain numeric wire values, not strings.
const text: integerWireDTO = {...wide, unsigned: "18446744073709551615"};
// @ts-expect-error A fixed-width safe integer retains its JavaScript number representation.
const bigintSmall: integerWireDTO = {...wide, small: 1n};
// @ts-expect-error Numeric projection cannot introduce null.
const nullWide: integerWireDTO = {...wide, signed: null};
void [wide, safe, exponent, text, bigintSmall, nullWide];
`)
	encoded, err := value.EncodeJSON(integerWireDTO{Signed: math.MinInt64, Unsigned: math.MaxUint64, Native: 42, NativeUnsigned: 42, Small: math.MinInt32, SmallUnsigned: math.MaxUint32})
	testcheck.NoError(t, err)
	module, err := filepath.Abs("../../typescript/src/json.ts")
	testcheck.NoError(t, err)
	command := exec.CommandContext(t.Context(), "node", "--input-type=module", "-e", `
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { registerHooks } from "node:module";
import { pathToFileURL } from "node:url";
`+sdkSourceResolution+`
const { parseJSON } = await import(pathToFileURL(process.argv[1]));
const value = parseJSON(readFileSync(0, "utf8"));
assert.deepEqual(value, {signed: -9223372036854775808n, unsigned: 18446744073709551615n, native: 42, nativeUnsigned: 42, small: -2147483648, smallUnsigned: 4294967295});
`, module)
	command.Stdin = strings.NewReader(encoded.String())
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("generated integer DTO does not match SDK decoding: %s\n%v", output, err)
	}
}

type genericWireEnvelope[T any] struct {
	Value    T                        `json:"value"`
	Children []genericWireEnvelope[T] `json:"children,omitempty"`
}

type genericWireDTO struct {
	Text   genericWireEnvelope[string]                      `json:"text"`
	Count  genericWireEnvelope[int32]                       `json:"count"`
	Nested genericWireEnvelope[genericWireEnvelope[string]] `json:"nested"`
}

func TestTypeScriptProjectionNamesGenericDeclarationsAndReferences(t *testing.T) {
	roots := []reflect.Type{reflect.TypeFor[genericWireDTO](), reflect.TypeFor[genericWireEnvelope[string]]()}
	var out strings.Builder
	testcheck.NoError(t, WriteTypeScriptTypes(&out, roots...))
	checkTypeScriptConsumer(t, out.String(), `import type { genericWireDTO, genericWireEnvelope_string, genericWireEnvelope_int32 } from "./types.generated.js";
const text: genericWireEnvelope_string = {value: "text", children: [{value: "child"}]};
const count: genericWireEnvelope_int32 = {value: 42};
const values: genericWireDTO = {text, count, nested: {value: text}};
// @ts-expect-error Independent instantiations retain their own value types.
const swapped: genericWireDTO = {...values, text: count};
// @ts-expect-error Recursive references retain their instantiated type.
const wrongChild: genericWireEnvelope_string = {value: "text", children: [count]};
void [text, count, values, swapped, wrongChild];
`)
	slices.Reverse(roots)
	var reordered strings.Builder
	testcheck.NoError(t, WriteTypeScriptTypes(&reordered, roots...))
	testcheck.Equal(t, reordered.String(), out.String(), "root ordering changed the generated names")
}

type genericWireEnvelope_string struct {
	Value bool `json:"value"`
}

func TestTypeScriptProjectionRejectsCollidingGenericNamesBeforePublication(t *testing.T) {
	roots := []reflect.Type{reflect.TypeFor[genericWireEnvelope[string]](), reflect.TypeFor[genericWireEnvelope_string]()}
	for range 2 {
		var out strings.Builder
		if err := WriteTypeScriptTypes(&out, roots...); err == nil || out.Len() != 0 {
			t.Fatalf("colliding projected names published output: %s, %v", out.String(), err)
		}
		slices.Reverse(roots)
	}
}

type enum string

func (enum) JSONSchemaEnum() []string { return []string{"ready", "closed"} }

type enum_Values struct {
	Label string `json:"label"`
}

func TestTypeScriptProjectionPreservesLegalDeclarationNamespaces(t *testing.T) {
	type number int32
	type await struct {
		Value string `json:"value"`
	}
	type private struct {
		Value string `json:"value"`
	}
	type async struct {
		Value string `json:"value"`
	}
	type readonly struct {
		Value string `json:"value"`
	}
	type infer int32
	type keyof int32
	type unique int32
	type declarationNames struct {
		State    enum     `json:"state"`
		Count    number   `json:"count"`
		Waiting  await    `json:"waiting"`
		Hidden   private  `json:"hidden"`
		Async    async    `json:"async"`
		Readonly readonly `json:"readonly"`
		Infer    infer    `json:"infer"`
		Keyof    keyof    `json:"keyof"`
		Unique   unique   `json:"unique"`
	}
	var out strings.Builder
	testcheck.NoError(t, WriteTypeScriptTypes(&out, reflect.TypeFor[declarationNames](), reflect.TypeFor[enum_Values]()))
	checkTypeScriptConsumer(t, out.String(), `import { enum_Values, type enum_, type number_, type await_, type private_, type async, type readonly_, type declarationNames, type enum_Values as ValuesDTO } from "./types.generated.js";
const state: enum_ = enum_Values[0];
const listProjection: ValuesDTO = {label: "independent type namespace"};
const count: number_ = 42;
const waiting: await_ = {value: "waiting"};
const hidden: private_ = {value: "hidden"};
const contextual: async = {value: "async"};
const readable: readonly_ = {value: "readonly"};
const composed: declarationNames = {state, count, waiting, hidden, async: contextual, readonly: readable, infer: 1, keyof: 2, unique: 3};
// @ts-expect-error Target names preserve the original numeric shape.
const wrongCount: number_ = "42";
// @ts-expect-error The type sharing the enum list's value name remains independent.
const wrongListProjection: ValuesDTO = enum_Values;
void [state, listProjection, count, waiting, hidden, contextual, readable, composed, wrongCount, wrongListProjection];
`)
}

func TestTypeScriptProjectionRejectsReservedNameCollisionsBeforePublication(t *testing.T) {
	type number int32
	type number_ string
	var out strings.Builder
	if err := WriteTypeScriptTypes(&out, reflect.TypeFor[number](), reflect.TypeFor[number_]()); err == nil || out.Len() != 0 {
		t.Fatalf("reserved declaration name collided after publication: %s, %v", out.String(), err)
	}
}

func TestTypeScriptProjectionPreservesContextualNames(t *testing.T) {
	type as string
	type asserts string
	type is string
	type satisfies string
	type intrinsic string
	type namespace string
	type contextualNames struct {
		Alias     as        `json:"alias"`
		Assertion asserts   `json:"assertion"`
		Predicate is        `json:"predicate"`
		Satisfied satisfies `json:"satisfied"`
		Intrinsic intrinsic `json:"intrinsic"`
		Namespace namespace `json:"namespace"`
	}
	var out strings.Builder
	testcheck.NoError(t, WriteTypeScriptTypes(&out, reflect.TypeFor[contextualNames]()))
	checkTypeScriptConsumer(t, out.String(), `import type { as_, asserts, is, satisfies, intrinsic, namespace, contextualNames } from "./types.generated.js";
const alias: as_ = "alias";
const assertion: asserts = "assertion";
const predicate: is = "predicate";
const satisfied: satisfies = "satisfied";
const intrinsicValue: intrinsic = "intrinsic";
const namespaceValue: namespace = "namespace";
const values: contextualNames = {alias, assertion, predicate, satisfied, intrinsic: intrinsicValue, namespace: namespaceValue};
// @ts-expect-error Renaming retains the original string shape.
const invalid: as_ = 42;
void [values, invalid];
`)
}

func TestTypeScriptProjectionRejectsContextualNameCollisionsBeforePublication(t *testing.T) {
	type as string
	type as_ bool
	roots := []reflect.Type{reflect.TypeFor[as](), reflect.TypeFor[as_]()}
	for range 2 {
		var out strings.Builder
		if err := WriteTypeScriptTypes(&out, roots...); err == nil || out.Len() != 0 {
			t.Fatalf("contextual name collision published output: %s, %v", out.String(), err)
		}
		slices.Reverse(roots)
	}
}

type httpProjectionPhase string

func (httpProjectionPhase) JSONSchemaEnum() []string { return []string{"draft", "ready"} }

type httpProjectionQuery struct {
	ID string `json:"id"`
}

type httpProjectionCreate struct {
	Title  string                 `json:"title"`
	Detail *httpProjectionSummary `json:"detail,omitempty"`
	Tags   []string               `json:"tags,omitempty"`
}

type httpProjectionSummary struct {
	Count int64 `json:"count"`
}

type httpInputs struct{}

type wireObject struct{}

type httpProjectionValue struct {
	Phase    httpProjectionPhase  `json:"phase"`
	Small    int32                `json:"small"`
	Signed   int64                `json:"signed"`
	Unsigned uint64               `json:"unsigned"`
	Title    *string              `json:"title"`
	Note     *string              `json:"note,omitempty"`
	Proto    *string              `json:"__proto__,omitempty"`
	Code     modeledWireCode      `json:"code"`
	Number   value.Number         `json:"number"`
	Payload  nullableWireJSON     `json:"payload"`
	Pair     [2]string            `json:"pair"`
	Next     *httpProjectionValue `json:"next,omitempty"`
}

func TestGeneratedHTTPConsumerPreservesOperationAndWireContracts(t *testing.T) {
	operations := []HTTPOperation{
		{Name: "lookup", Method: http.MethodGet, Path: "/api/items", SuccessStatus: http.StatusOK, Input: reflect.TypeFor[httpProjectionQuery](), Output: reflect.TypeFor[httpProjectionValue]()},
		{Name: "create", Method: http.MethodPost, Path: "/api/items", SuccessStatus: http.StatusOK, Input: reflect.TypeFor[httpProjectionCreate](), Output: reflect.TypeFor[httpProjectionValue]()},
		{Name: "summary", Method: http.MethodGet, Path: "/api/summary", SuccessStatus: http.StatusOK, Output: reflect.TypeFor[httpProjectionSummary]()},
		{Name: "close", Method: http.MethodPost, Path: "/api/close", SuccessStatus: http.StatusNoContent},
		{Name: "echo", Method: http.MethodPost, Path: "/api/echo", SuccessStatus: http.StatusOK, Input: reflect.TypeFor[nullableWireJSON]()},
		{Name: "opaque", Method: http.MethodGet, Path: "/api/opaque", SuccessStatus: http.StatusOK, Output: reflect.TypeFor[nullableWireJSON]()},
		{Name: "__proto__", Method: http.MethodGet, Path: "/api/prototype-name", SuccessStatus: http.StatusOK, Output: reflect.TypeFor[httpProjectionSummary]()},
	}
	var out strings.Builder
	testcheck.NoError(t, WriteTypeScriptHTTP(&out, operations, reflect.TypeFor[httpInputs](), reflect.TypeFor[wireObject]()))
	checkTypeScriptConsumer(t, out.String(), `
import { decodeWireValue, httpRequest, type HTTPOutputs, type httpProjectionValue } from "./types.generated.js";
import { ExactNumber } from "@frame/sdk/json";
const value: httpProjectionValue = {phase: "ready", small: 42, signed: -9223372036854775808n, unsigned: 18446744073709551615n, title: "title", code: "encoded", number: new ExactNumber("1e400"), payload: null, pair: ["left", "right"]};
const method: "GET" = httpRequest("lookup", {id: "item"}).method;
const lookup: HTTPOutputs["lookup"] = httpRequest("lookup", {id: "item"}).decode(value);
const summary: HTTPOutputs["summary"] = httpRequest("summary", undefined).decode({count: 1});
const acknowledged: void = httpRequest("close", undefined).decode(null);
const checked: httpProjectionValue = decodeWireValue("httpProjectionValue", value);
httpRequest("lookup", {id: "item"});
httpRequest("create", {title: "title"});
httpRequest("summary", undefined);
// @ts-expect-error The endpoint alone chooses its input; inference cannot widen to another operation.
httpRequest("lookup", {title: "title"});
// @ts-expect-error A body for another operation cannot select a different endpoint implicitly.
httpRequest("create", {id: "item"});
// @ts-expect-error An operation with no request body does not accept an arbitrary object.
httpRequest("summary", {});
// @ts-expect-error The operation owns its result type; a consumer cannot claim another response.
const wrongResult: HTTPOutputs["summary"] = httpRequest("lookup", {id: "item"}).decode(value);
// @ts-expect-error Enum membership comes from the Go source, not its underlying string model.
const unknownPhase: httpProjectionValue = {...value, phase: "unknown"};
// @ts-expect-error A private codec representation is not the declared JSON value.
const privateCode: httpProjectionValue = {...value, code: {privateValue: "encoded"}};
// @ts-expect-error A required pointer is present and non-null on the wire.
const nullTitle: httpProjectionValue = {...value, title: null};
void [method, lookup, summary, acknowledged, checked, wrongResult, unknownPhase, privateCode, nullTitle];
`)
	const consumer = `
import assert from "node:assert/strict";
import { ExactNumber, parseJSON } from "@frame/sdk/json";
import { decodeWireValue, httpRequest } from "./types.generated.ts";

const valid = parseJSON('{"phase":"ready","small":2147483647,"signed":-9223372036854775808,"unsigned":18446744073709551615,"title":"title","code":"encoded","number":1e400,"payload":null,"pair":["left","right"]}');
assert.deepEqual(httpRequest("lookup", {id: "item"}).decode(valid), valid);
assert.deepEqual(decodeWireValue("httpProjectionValue", valid), valid);
let reads = 0;
const observed = {...valid, get small() { reads++; return 42; }};
assert.equal(decodeWireValue("httpProjectionValue", observed), observed);
assert.equal(reads, 1);
const nested = {...valid, next: valid};
assert.equal(decodeWireValue("httpProjectionValue", nested), nested);
assert.throws(() => decodeWireValue("httpProjectionValue", {...valid, next: {}}), TypeError);
const named = {...valid, ["__proto__"]: "declared"};
assert.equal(decodeWireValue("httpProjectionValue", named), named);
assert.throws(() => decodeWireValue("httpProjectionValue", {...valid, ["__proto__"]: 1}), TypeError);
const inherited = Object.assign(Object.create({small: 42}), valid);
delete inherited.small;
assert.throws(() => decodeWireValue("httpProjectionValue", inherited), TypeError);
assert.equal(httpRequest("opaque", undefined).decode(null), null);
assert.equal(httpRequest("close", undefined).decode(null), undefined);
assert.deepEqual(httpRequest("__proto__", undefined).decode({count: 1}), {count: 1});
assert.deepEqual(httpRequest("lookup", {id: "item"}).decode({...valid, signed: new ExactNumber("42.0")}), {...valid, signed: new ExactNumber("42.0")});

const missingTitle = {...valid};
delete missingTitle.title;
for (const invalid of [
  null, {}, {...valid, phase: "unknown"}, {...valid, extra: true}, missingTitle,
  {...valid, title: null}, {...valid, note: null}, {...valid, note: undefined},
  {...valid, small: 2147483648}, {...valid, small: -2147483649}, {...valid, small: 0.5},
  {...valid, signed: -9223372036854775809n}, {...valid, signed: 9223372036854775808n},
  {...valid, signed: new ExactNumber("0.1")}, {...valid, unsigned: -1n},
  {...valid, unsigned: 18446744073709551616n}, {...valid, number: "1e400"},
  {...valid, number: Number.POSITIVE_INFINITY}, {...valid, code: {privateValue: "encoded"}},
  {...valid, pair: ["left"]}, {...valid, pair: ["left", "right", "extra"]},
]) assert.throws(() => httpRequest("lookup", {id: "item"}).decode(invalid), TypeError);
assert.throws(() => httpRequest("close", undefined).decode({}), TypeError);
assert.throws(() => httpRequest("lookup", {id: "item"}).decode({count: 1}), TypeError);
assert.throws(() => decodeWireValue("toString", valid), TypeError);
assert.throws(() => httpRequest("lookup", {}), TypeError);
assert.throws(() => httpRequest("lookup", {id: 1}), TypeError);
assert.throws(() => httpRequest("lookup", {id: "item", extra: true}), TypeError);
assert.throws(() => httpRequest("create", {id: "item"}), TypeError);
assert.throws(() => httpRequest("summary", {get unexpected() { assert.fail("read unexpected input"); }}), TypeError);
assert.throws(() => httpRequest("toString", undefined), TypeError);
const input = {title: "title"};
const prepared = httpRequest("create", input);
input.title = "replacement";
assert.equal(prepared.body, '{"title":"title"}');
assert.equal(prepared.path, "/api/items");
for (const [operation, key] of [["lookup", "id"], ["create", "title"]]) {
  let reads = 0;
  const prepared = httpRequest(operation, {get [key]() { return ++reads === 1 ? "original" : "replacement"; }});
  const sent = operation === "lookup" ? new URLSearchParams(prepared.path.split("?")[1]).get(key) : parseJSON(prepared.body)[key];
  assert.equal(sent, "original", operation);
  assert.equal(reads, 1, operation);
}
let detailReads = 0;
const detail = {get count() { return new ExactNumber(++detailReads === 1 ? "42.0" : "43.0"); }};
assert.equal(httpRequest("create", {title: "nested", detail}).body, '{"title":"nested","detail":{"count":42.0}}');
assert.equal(detailReads, 1);
const date = new Date("2020-02-01T00:00:00Z");
assert.equal(httpRequest("echo", {date}).body, '{"date":"2020-02-01T00:00:00.000Z"}');
const shared = {["__proto__"]: "own"};
assert.equal(httpRequest("echo", [shared, shared]).body, '[{"__proto__":"own"},{"__proto__":"own"}]');
shared.cycle = shared;
assert.throws(() => httpRequest("echo", shared), TypeError);
assert.throws(() => httpRequest("create", {title: "a", tags: Array(1)}), TypeError);
assert.throws(() => httpRequest("create", {title: "a", extra: undefined}), TypeError);
assert.throws(() => httpRequest("lookup", Object.defineProperty({}, "id", {value: "invisible"})), TypeError);
assert.throws(() => httpRequest("lookup", Object.assign(Object.create({}), {id: "custom"})), TypeError);
assert.equal(httpRequest("lookup", Object.assign(Object.create(null), {id: "plain"})).path, "/api/items?id=plain");
assert.equal(httpRequest("summary", undefined).path, "/api/summary");
for (const id of ["item", ".", "..", "", "slash?/%", "空 格", "a+b&x=y#fragment"]) {
  const url = new URL(httpRequest("lookup", {id}).path, "https://example.invalid");
  assert.equal(url.origin, "https://example.invalid");
  assert.equal(url.pathname, "/api/items");
  assert.equal(url.hash, "");
  assert.deepEqual([...url.searchParams], [["id", id]]);
}
`
	const loader = `
import { registerHooks } from "node:module";
import { pathToFileURL } from "node:url";

const jsonModule = pathToFileURL(process.argv[2]).href;
` + sdkSourceResolution + `
registerHooks({
  resolve(specifier, context, nextResolve) {
    if (specifier === "@frame/sdk/json") return {url: jsonModule, shortCircuit: true};
    return nextResolve(specifier, context);
  },
});
await import("./consumer.mjs");
`
	directory := t.TempDir()
	for _, file := range []struct{ name, source string }{
		{name: "types.generated.ts", source: out.String()},
		{name: "consumer.mjs", source: consumer},
		{name: "loader.mjs", source: loader},
	} {
		testcheck.NoError(t, os.WriteFile(filepath.Join(directory, file.name), []byte(file.source), 0600))
	}
	module, err := filepath.Abs("../../typescript/src/json.ts")
	testcheck.NoError(t, err)
	command := exec.CommandContext(t.Context(), "node", filepath.Join(directory, "loader.mjs"), module)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("generated HTTP boundary changed its source contract: %s\n%v", output, err)
	}
}

type httpOptionalQuery struct {
	ID string `json:"id,omitempty"`
}

type httpNumericQuery struct {
	ID int32 `json:"id"`
}

type HTTPInputs struct{}

type wire string

func (wire) JSONSchemaEnum() []string { return []string{"value"} }

type matchesWire string

func (matchesWire) JSONSchemaEnum() []string { return []string{"value"} }

type Values struct{}

func TestTypeScriptHTTPRejectsInvalidContractsBeforePublication(t *testing.T) {
	valid := HTTPOperation{Name: "lookup", Method: http.MethodGet, Path: "/api/items", SuccessStatus: http.StatusOK, Input: reflect.TypeFor[httpProjectionQuery](), Output: reflect.TypeFor[httpProjectionSummary]()}
	for _, test := range []struct {
		name       string
		operations []HTTPOperation
		roots      []reflect.Type
	}{
		{name: "empty operations"},
		{name: "duplicate operation", operations: []HTTPOperation{valid, valid}},
		{name: "duplicate binding", operations: []HTTPOperation{valid, {Name: "other", Method: valid.Method, Path: valid.Path, SuccessStatus: valid.SuccessStatus}}},
		{name: "unsupported method", operations: []HTTPOperation{{Name: "edit", Method: http.MethodPut, Path: "/api/items", SuccessStatus: http.StatusOK}}},
		{name: "unsupported success", operations: []HTTPOperation{{Name: "created", Method: http.MethodPost, Path: "/api/items", SuccessStatus: http.StatusCreated}}},
		{name: "body on no content", operations: []HTTPOperation{{Name: "close", Method: http.MethodPost, Path: "/api/items", SuccessStatus: http.StatusNoContent, Output: reflect.TypeFor[httpProjectionSummary]()}}},
		{name: "dynamic path", operations: []HTTPOperation{{Name: "lookup", Method: http.MethodGet, Path: "/api/items/{id}", SuccessStatus: http.StatusOK, Input: valid.Input}}},
		{name: "relative path", operations: []HTTPOperation{{Name: "lookup", Method: http.MethodGet, Path: "api/items", SuccessStatus: http.StatusOK}}},
		{name: "query in path", operations: []HTTPOperation{{Name: "lookup", Method: http.MethodGet, Path: "/api/items?id=one", SuccessStatus: http.StatusOK}}},
		{name: "network path", operations: []HTTPOperation{{Name: "lookup", Method: http.MethodGet, Path: "//other.invalid/items", SuccessStatus: http.StatusOK}}},
		{name: "dot segment", operations: []HTTPOperation{{Name: "lookup", Method: http.MethodGet, Path: "/api/../items", SuccessStatus: http.StatusOK}}},
		{name: "backslash path", operations: []HTTPOperation{{Name: "lookup", Method: http.MethodGet, Path: "/api\\items", SuccessStatus: http.StatusOK}}},
		{name: "encoded dot segment", operations: []HTTPOperation{{Name: "lookup", Method: http.MethodGet, Path: "/api/%2e%2e/items", SuccessStatus: http.StatusOK}}},
		{name: "optional query member", operations: []HTTPOperation{{Name: "lookup", Method: http.MethodGet, Path: valid.Path, SuccessStatus: http.StatusOK, Input: reflect.TypeFor[httpOptionalQuery]()}}},
		{name: "numeric query member", operations: []HTTPOperation{{Name: "lookup", Method: http.MethodGet, Path: valid.Path, SuccessStatus: http.StatusOK, Input: reflect.TypeFor[httpNumericQuery]()}}},
		{name: "unsupported output", operations: []HTTPOperation{{Name: "lookup", Method: http.MethodGet, Path: valid.Path, SuccessStatus: http.StatusOK, Output: reflect.TypeFor[func()]()}}},
		{name: "unsupported response model", operations: []HTTPOperation{{Name: "lookup", Method: http.MethodGet, Path: valid.Path, SuccessStatus: http.StatusOK, Output: reflect.TypeFor[numericWireEnum]()}}},
		{name: "reserved type", operations: []HTTPOperation{valid}, roots: []reflect.Type{reflect.TypeFor[HTTPInputs]()}},
		{name: "enum and table binding", operations: []HTTPOperation{valid}, roots: []reflect.Type{reflect.TypeFor[wire]()}},
		{name: "enum and matcher binding", operations: []HTTPOperation{valid}, roots: []reflect.Type{reflect.TypeFor[matchesWire](), reflect.TypeFor[Values]()}},
	} {
		t.Run(test.name, func(t *testing.T) {
			const original = "previous artifact"
			var out strings.Builder
			out.WriteString(original)
			testcheck.Error(t, WriteTypeScriptHTTP(&out, test.operations, test.roots...), "invalid HTTP contract was accepted")
			testcheck.Equal(t, out.String(), original, "rejected configuration changed the published artifact")
		})
	}
}

type publishedPhase string

func (publishedPhase) JSONSchemaEnum() []string { return []string{"draft", "ready"} }

type capturedPhase string

var phaseNames = []string{"ready"}

func (capturedPhase) JSONSchemaEnum() []string { return phaseNames }

func TestProjectionAndDirectDecodeUseTheNestedTypeAdmission(t *testing.T) {
	type response struct {
		Phase capturedPhase `json:"phase"`
	}
	var result response
	testcheck.NoError(t, value.DecodeValue([]byte(`{"phase":"ready"}`), &result, "result"))
	phaseNames[0] = "changed"
	defer func() { phaseNames[0] = "ready" }()

	encoding, err := value.EncodingOf(reflect.TypeFor[*capturedPhase]())
	testcheck.NoError(t, err)
	if encoding.Model != reflect.TypeFor[capturedPhase]() || !slices.Equal(encoding.Enum, []string{"ready"}) {
		t.Fatalf("pointer lost its admitted encoding: %+v", encoding)
	}
	encoding.Enum[0] = "edited"
	var phase capturedPhase
	if err := value.DecodeValue([]byte(`"ready"`), &phase, "phase"); err != nil || phase != result.Phase {
		t.Errorf("standalone phase differs from its enclosing type: %q, %v", phase, err)
	}
	var out strings.Builder
	testcheck.NoError(t, WriteTypeScriptTypes(&out, reflect.TypeFor[response]()))
	if !strings.Contains(out.String(), `capturedPhaseValues = ["ready"]`) {
		t.Fatalf("generated vocabulary changed after admission: %s", out.String())
	}
}

func TestTypeScriptUsesThePublishedEnumVocabulary(t *testing.T) {
	var out strings.Builder
	testcheck.NoError(t, WriteTypeScriptTypes(&out, reflect.TypeFor[publishedPhase]()))
	checkTypeScriptConsumer(t, out.String(), `
import type { publishedPhase } from "./types.generated.js";
const admitted: publishedPhase = "ready";
// @ts-expect-error The published enum is closed over its owner's vocabulary.
const invalid: publishedPhase = "invented";
void [admitted, invalid];
`)
}

type publishedNarrowedPhase struct{ value string }

func (publishedNarrowedPhase) JSONSchemaModel() any           { return publishedPhase("") }
func (publishedNarrowedPhase) JSONSchemaEnum() []string       { return []string{"ready", "closed"} }
func (v publishedNarrowedPhase) MarshalJSON() ([]byte, error) { return json.Marshal(v.value) }
func (v *publishedNarrowedPhase) UnmarshalJSON(raw []byte) error {
	return json.Unmarshal(raw, &v.value)
}

type publishedWrappedPhase struct{ inner publishedNarrowedPhase }

func (publishedWrappedPhase) JSONSchemaModel() any           { return publishedNarrowedPhase{} }
func (v publishedWrappedPhase) MarshalJSON() ([]byte, error) { return json.Marshal(v.inner.value) }
func (v *publishedWrappedPhase) UnmarshalJSON(raw []byte) error {
	return json.Unmarshal(raw, &v.inner.value)
}

func TestGeneratedConsumerKeepsComposedEnumConstraints(t *testing.T) {
	var out strings.Builder
	testcheck.NoError(t, WriteTypeScriptHTTP(&out, []HTTPOperation{{Name: "phase", Method: http.MethodGet, Path: "/phase", SuccessStatus: http.StatusOK, Output: reflect.TypeFor[publishedWrappedPhase]()}}))
	checkTypeScriptConsumer(t, out.String(), `
import type {publishedWrappedPhase} from "./types.generated.js";
const admitted: publishedWrappedPhase = "ready";
// @ts-expect-error The codec cannot expand its model's vocabulary.
const draft: publishedWrappedPhase = "draft";
// @ts-expect-error The model cannot expand its codec's vocabulary.
const closed: publishedWrappedPhase = "closed";
void [admitted, draft, closed];
`)
	directory := t.TempDir()
	testcheck.NoError(t, os.WriteFile(filepath.Join(directory, "types.generated.ts"), []byte(out.String()), 0600))
	const consumer = `import assert from "node:assert/strict";
import {httpRequest} from "./types.generated.ts";
assert.equal(httpRequest("phase", undefined).decode("ready"), "ready");
for (const invalid of ["draft", "closed", "invented", null, 42])
  assert.throws(() => httpRequest("phase", undefined).decode(invalid), TypeError);
`
	path := filepath.Join(directory, "consumer.mjs")
	testcheck.NoError(t, os.WriteFile(path, []byte(consumer), 0600))
	if output, err := exec.CommandContext(t.Context(), "node", path).CombinedOutput(); err != nil {
		t.Fatalf("generated enum admission changed its model: %s, %v", output, err)
	}
}

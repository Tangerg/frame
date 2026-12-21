package browser

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"reflect"
	"slices"
	"strings"

	"github.com/Tangerg/frame/internal/tsliteral"
	"github.com/Tangerg/frame/internal/tsmodel"
	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
)

// The application binds its handlers from these same declarations. Projection
// must not introduce a separately maintained client schema or response type.
type HTTPOperation struct {
	Name          string
	Method        string
	Path          string
	SuccessStatus int
	Input         reflect.Type
	Output        reflect.Type
}

func WriteTypeScriptHTTP(out io.Writer, operations []HTTPOperation, roots ...reflect.Type) error {
	if len(operations) == 0 {
		return errors.New("http projection: operations are required")
	}
	roots = slices.Clone(roots)
	seen := make(map[string]bool, len(operations))
	patterns := make(map[string]bool, len(operations))
	for _, operation := range operations {
		if err := operation.validate(); err != nil {
			return err
		}
		pattern := operation.Method + " " + operation.Path
		if seen[operation.Name] || patterns[pattern] {
			return fmt.Errorf("http projection: duplicate operation %q", operation.Name)
		}
		seen[operation.Name], patterns[pattern] = true, true
		for _, model := range []reflect.Type{operation.Input, operation.Output} {
			if model != nil {
				roots = append(roots, model)
			}
		}
	}
	emitter, err := newTypeScriptEmitter(roots)
	if err != nil {
		return err
	}
	for _, reserved := range []string{"HTTPInputs", "HTTPOutputs", "HTTPMessage", "WireValues"} {
		if _, exists := emitter.Types[reserved]; exists {
			return fmt.Errorf("http projection: generated name %s is reserved", reserved)
		}
	}
	if err := emitter.writeHTTPOperations(operations); err != nil {
		return err
	}
	return emitter.Finish(out)
}

func (o HTTPOperation) validate() error {
	if !frame.ValidName(o.Name) || !strings.HasPrefix(o.Path, "/") || strings.ContainsAny(o.Path, "{}?#\\ \t\r\n") {
		return fmt.Errorf("http projection: invalid operation %q", o.Name)
	}
	parsed, err := url.ParseRequestURI(o.Path)
	if err != nil || strings.HasPrefix(o.Path, "//") || parsed.Path != path.Clean(parsed.Path) || strings.ContainsAny(parsed.Path, "\\{}") {
		return fmt.Errorf("http projection: %s requires a canonical absolute path", o.Name)
	}
	if o.Method != http.MethodGet && o.Method != http.MethodPost {
		return fmt.Errorf("http projection: %s requires a GET or POST binding", o.Name)
	}
	if o.SuccessStatus != http.StatusOK && o.SuccessStatus != http.StatusNoContent {
		return fmt.Errorf("http projection: %s requires a JSON response or no-content acknowledgement", o.Name)
	}
	if o.SuccessStatus == http.StatusNoContent && o.Output != nil {
		return fmt.Errorf("http projection: %s has a body for a no-content acknowledgement", o.Name)
	}
	if o.Method == http.MethodGet {
		return o.validateQueryInputs()
	}
	return nil
}

func (o HTTPOperation) validateQueryInputs() error {
	if o.Input == nil {
		return nil
	}
	encoding, err := framevalue.EncodingOf(o.Input)
	if err != nil {
		return err
	}
	if encoding.Model.Kind() != reflect.Struct {
		return fmt.Errorf("http projection: %s query input must be an object", o.Name)
	}
	for _, field := range framevalue.Fields(o.Input) {
		if field.Optional || field.Type.Kind() != reflect.String {
			return fmt.Errorf("http projection: %s query input %s must be a required string", o.Name, field.Name)
		}
	}
	return nil
}

func (e *typeScriptEmitter) writeHTTPOperations(operations []HTTPOperation) error {
	if err := e.ReserveValues("http projection", "httpOperations", "httpRequest", "captureJSONInput", "stringifyJSON", "prepareHTTPInput", "decodeHTTPResult", "wireValues", "decodeWireValue"); err != nil {
		return err
	}
	var bindings strings.Builder
	body, capture := "undefined", "input"
	for _, operation := range operations {
		if operation.Input != nil {
			capture = "captureJSONInput(input)"
			if operation.Method == http.MethodPost {
				body = `method === "POST" && captured !== undefined ? stringifyJSON(captured) : undefined`
			}
		}
		inputCheck, err := e.httpMessageMatcher(operation.Input)
		if err != nil {
			return err
		}
		outputCheck, err := e.httpMessageMatcher(operation.Output)
		if err != nil {
			return err
		}
		fmt.Fprintf(&bindings, `  %s: {
    method: %s, path: %s, status: %d,
    accepts: %s,
    returns: %s,
  },
`, tsliteral.ComputedKey(operation.Name), tsliteral.String(operation.Method), tsliteral.String(operation.Path), operation.SuccessStatus, inputCheck, outputCheck)
	}
	if capture != "input" {
		names := "captureJSONInput"
		if body != "undefined" {
			names += ", stringifyJSON"
		}
		fmt.Fprintf(e, "import { %s } from \"@frame/sdk/json\";\n\n", names)
	}
	if err := e.writeWireMatchers(); err != nil {
		return err
	}
	fmt.Fprintf(e, "const httpOperations = {\n%s} as const;\n\n", bindings.String())
	fmt.Fprintf(e, `type HTTPMessage<Matcher> = Matcher extends (value: unknown) => value is infer T ? T : void;
export type HTTPInputs = { readonly [K in keyof typeof httpOperations]: HTTPMessage<(typeof httpOperations)[K]["accepts"]> };
export type HTTPOutputs = { readonly [K in keyof typeof httpOperations]: HTTPMessage<(typeof httpOperations)[K]["returns"]> };

function prepareHTTPInput(matches: ((value: unknown) => boolean) | undefined, input: unknown): unknown {
  const captured = matches ? %s : input;
  if (matches ? !matches(captured) : captured !== undefined) throw new TypeError("invalid application request");
  return captured;
}

function decodeHTTPResult(matches: ((value: unknown) => boolean) | undefined, value: unknown): unknown {
  if (matches ? !matches(value) : value !== null) throw new TypeError("invalid application response");
  return matches ? value : undefined;
}

export function httpRequest<K extends keyof HTTPInputs>(operation: K, input: NoInfer<HTTPInputs[K]>) {
  if (!Object.hasOwn(httpOperations, operation))
    throw new TypeError("unknown application operation");
  const contract = httpOperations[operation];
  const captured = prepareHTTPInput(contract.accepts, input);
  const method: string = contract.method;
  let path: string = contract.path;
  if (method === "GET" && captured !== undefined) {
    const query = new URLSearchParams(Object.entries(captured as object));
    if (query.size) path += "?" + query.toString();
  }
  return {
    method: contract.method as (typeof httpOperations)[K]["method"],
    path,
    status: contract.status as (typeof httpOperations)[K]["status"],
    body: %s,
    decode: (value: unknown): HTTPOutputs[K] => decodeHTTPResult(contract.returns, value) as HTTPOutputs[K],
  };
}

`, capture, body)
	e.writeValueDecoders("WireValues", "decodeWireValue", "invalid application value")
	return nil
}

func (e *typeScriptEmitter) httpMessageMatcher(model reflect.Type) (string, error) {
	if model == nil {
		return "undefined", nil
	}
	name := tsmodel.TypeName(model)
	if declaration, exists := e.Types[name]; exists && declaration.Source == model {
		return "matchesWire" + name, nil
	}
	spelling, err := e.renderMessage(model)
	if err != nil {
		return "", err
	}
	check, err := e.validateWireType(model, "value")
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("(value: unknown): value is %s => %s", spelling, check), nil
}

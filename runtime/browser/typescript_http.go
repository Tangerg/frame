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
	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
)

// HTTPOperation is one request of an application's own HTTP API. Mount the
// handlers and generate the client from the same values.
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
		return errors.New("typescript: an HTTP client needs at least one operation")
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
			return fmt.Errorf("typescript: the name or the path of operation %q (%s) is already used", operation.Name, pattern)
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
	for _, reserved := range []string{"HTTPInputs", "HTTPOutputs", "WireValues", "WireCheck"} {
		if _, exists := emitter.Types[reserved]; exists {
			return fmt.Errorf("typescript: the HTTP client has its own type %s; rename the Go type", reserved)
		}
	}
	if err := emitter.writeHTTPOperations(operations); err != nil {
		return err
	}
	return emitter.Finish(out)
}

func (o HTTPOperation) validate() error {
	if !frame.ValidName(o.Name) {
		return fmt.Errorf("typescript: %q is not a valid name for an operation", o.Name)
	}
	parsed, err := url.ParseRequestURI(o.Path)
	if err != nil || !strings.HasPrefix(o.Path, "/") || strings.HasPrefix(o.Path, "//") || parsed.Path != path.Clean(parsed.Path) ||
		strings.ContainsAny(o.Path, "?#\\ \t\r\n") || strings.ContainsAny(parsed.Path, "\\{}") {
		return fmt.Errorf("typescript: the path %q of operation %s must be a fixed, absolute path such as /tasks/open", o.Path, o.Name)
	}
	if o.Method != http.MethodGet && o.Method != http.MethodPost {
		return fmt.Errorf("typescript: operation %s must use GET or POST, not %q", o.Name, o.Method)
	}
	if o.SuccessStatus != http.StatusOK && o.SuccessStatus != http.StatusNoContent {
		return fmt.Errorf("typescript: operation %s must succeed with status 200 or 204, not %d", o.Name, o.SuccessStatus)
	}
	if o.SuccessStatus == http.StatusNoContent && o.Output != nil {
		return fmt.Errorf("typescript: operation %s succeeds with status 204, so it cannot have an output", o.Name)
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
		return fmt.Errorf("typescript: the input of the GET operation %s must be a struct", o.Name)
	}
	for _, field := range framevalue.Fields(o.Input) {
		if field.Optional || field.Type.Kind() != reflect.String {
			return fmt.Errorf("typescript: %s in the input of the GET operation %s must be a required string", field.Name, o.Name)
		}
	}
	return nil
}

func (e *typeScriptEmitter) writeHTTPOperations(operations []HTTPOperation) error {
	var bindings strings.Builder
	body, capture := "undefined", "input"
	for _, operation := range operations {
		if operation.Input != nil {
			capture = "contract.accepts === undefined ? input : captureJSONInput(input)"
			if operation.Method == http.MethodPost {
				body = `method === "POST" && captured !== undefined ? stringifyJSON(captured) : undefined`
			}
		}
		inputCheck, err := e.httpMessageCheck(operation.Input)
		if err != nil {
			return err
		}
		outputCheck, err := e.httpMessageCheck(operation.Output)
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
	for _, messages := range []struct {
		name  string
		model func(HTTPOperation) reflect.Type
	}{
		{"HTTPInputs", func(o HTTPOperation) reflect.Type { return o.Input }},
		{"HTTPOutputs", func(o HTTPOperation) reflect.Type { return o.Output }},
	} {
		if err := writeMessageMap(e, messages.name, operations, func(o HTTPOperation) (string, reflect.Type) {
			return o.Name, messages.model(o)
		}); err != nil {
			return err
		}
	}
	if err := e.WriteWireChecks(); err != nil {
		return err
	}
	fmt.Fprintf(e, "const httpOperations = {\n%s} as const;\n\n", bindings.String())
	fmt.Fprintf(e, `function checkHTTPMessage(message: string, check: WireCheck | undefined, value: unknown, empty: null | undefined): void {
  const result = check ? check(value) : value === empty || " is not " + empty;
  if (result !== true) throw new TypeError(message + result);
}

export function httpRequest<K extends keyof HTTPInputs>(operation: K, input: NoInfer<HTTPInputs[K]>) {
  const contract = httpOperations[operation];
  const captured: unknown = %s;
  checkHTTPMessage(operation + " request", contract.accepts, captured, undefined);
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
    decode: (value: unknown): HTTPOutputs[K] => {
      checkHTTPMessage(operation + " response", contract.returns, value, null);
      return (contract.returns === undefined ? undefined : value) as HTTPOutputs[K];
    },
  };
}

`, capture, body)
	e.WriteValueDecoders("WireValues", "decodeWireValue")
	return nil
}

func (e *typeScriptEmitter) httpMessageCheck(model reflect.Type) (string, error) {
	if model == nil {
		return "undefined", nil
	}
	check, err := e.CheckOf(model, "value")
	return "(value: unknown) => " + check, err
}

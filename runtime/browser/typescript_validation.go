package browser

import (
	"fmt"
	"strings"

	"github.com/Tangerg/frame/internal/tsliteral"
)

func (e *typeScriptEmitter) writeProtocolDecoders() error {
	var outputs strings.Builder
	for _, method := range controlMethods {
		check := `value === null || " is not null"`
		if method.output.goType != nil {
			var err error
			check, err = e.CheckOf(method.output.goType, "value")
			if err != nil {
				return err
			}
		}
		fmt.Fprintf(&outputs, "  %s: (value) => %s,\n", tsliteral.ComputedKey(method.name), check)
	}
	if err := e.WriteWireChecks(); err != nil {
		return err
	}
	e.WriteValueDecoders("ProtocolValues", "decodeProtocolValue")
	fmt.Fprintf(e, `const controlOutputs: Readonly<Record<keyof ControlOutputs, WireCheck>> = {
%s};

export function decodeControlOutput<K extends keyof ControlOutputs>(method: K, value: unknown): ControlOutputs[K] {
  const result = controlOutputs[method](value);
  if (result !== true) throw new TypeError(method + " response" + result);
  return (value === null ? undefined : value) as ControlOutputs[K];
}

export function isControlProblem(value: unknown): value is HTTPProblem & { code: (typeof CONTROL_ERROR_CODES)[number] } {
  return HTTPProblemCheck(value) === true &&
    CONTROL_ERROR_CODES.includes((value as HTTPProblem).code as (typeof CONTROL_ERROR_CODES)[number]);
}

`, outputs.String())
	return nil
}

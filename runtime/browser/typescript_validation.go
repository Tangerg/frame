package browser

import (
	"fmt"

	"github.com/Tangerg/frame/internal/tsliteral"
)

// Typed captures and response admission use the same Go declarations. A JSON
// round trip cannot establish a protocol type or settle an operation by itself.
func (e *typeScriptEmitter) writeProtocolDecoders() error {
	if err := e.ReserveValues("control decoders", "wireValues", "decodeProtocolValue", "controlOutputs", "decodeControlOutput", "isControlProblem"); err != nil {
		return err
	}
	if err := e.WriteWireMatchers(); err != nil {
		return err
	}
	e.WriteValueDecoders("ProtocolValues", "decodeProtocolValue", "invalid protocol value")
	e.WriteString("const controlOutputs = {\n")
	for _, method := range controlMethods {
		check := "value === null"
		if method.output.goType != nil {
			var err error
			check, err = e.ValidateWireType(method.output.goType, "value")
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

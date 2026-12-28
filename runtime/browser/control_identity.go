package browser

import (
	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
	"github.com/samber/lo"
)

type controlSchema func() ([]byte, error)

func (s controlSchema) MarshalJSON() ([]byte, error) { return s() }

func protocolIdentity(methods []controlMethod) (string, error) {
	type operation struct {
		Input   controlSchema `json:"input"`
		Output  controlSchema `json:"output,omitzero"`
		Mutates bool          `json:"mutates"`
	}
	type problem struct {
		Status  int  `json:"status"`
		Refuses bool `json:"refuses"`
	}
	operations := lo.SliceToMap(methods, func(method controlMethod) (string, operation) {
		return method.name, operation{Input: method.input.schema, Output: method.output.schema, Mutates: method.effect == mutates}
	})
	problems := lo.SliceToMap(controlProblems, func(p controlProblem) (string, problem) { return p.code, problem{p.status, p.refuses} })
	contract, err := framevalue.EncodeJSON(struct {
		Methods       map[string]operation `json:"methods"`
		Problems      map[string]problem   `json:"problems"`
		Envelope      controlSchema        `json:"envelope"`
		Problem       controlSchema        `json:"problem"`
		MaxNameBytes  int                  `json:"maxNameBytes"`
		DigestPattern string               `json:"digestPattern"`
	}{Methods: operations, Problems: problems, Envelope: framevalue.SchemaFor[HTTPEnvelope], Problem: framevalue.SchemaFor[HTTPProblem], MaxNameBytes: frame.MaxNameBytes, DigestPattern: framevalue.DigestPattern()})
	if err != nil {
		return "", err
	}
	return frame.ProtocolNamespace + "control/" + contract.Digest().String(), nil
}

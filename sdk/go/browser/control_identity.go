package browser

import (
	"github.com/Tangerg/frame/sdk/go"
	"github.com/Tangerg/frame/sdk/go/value"
	"github.com/samber/lo"
)

// The generator hashes the published schemas. Its Go and TypeScript outputs
// carry the same constant without deriving the schemas during Host startup.
type controlSchema func() ([]byte, error)

func (schema controlSchema) MarshalJSON() ([]byte, error) { return schema() }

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
		return string(method.name), operation{method.input.schema, method.output.schema, method.effect == mutates}
	})
	problems := lo.SliceToMap(controlProblems, func(p httpProblemKind) (string, problem) { return p.code, problem{p.status, p.refuses} })
	contract, err := value.EncodeJSON(struct {
		Methods       map[string]operation `json:"methods"`
		Problems      map[string]problem   `json:"problems"`
		Envelope      controlSchema        `json:"envelope"`
		Problem       controlSchema        `json:"problem"`
		MaxNameBytes  int                  `json:"maxNameBytes"`
		DigestPattern string               `json:"digestPattern"`
	}{operations, problems, value.SchemaFor[HTTPEnvelope], value.SchemaFor[HTTPProblem], frame.MaxNameBytes, value.DigestPattern()})
	if err != nil {
		return "", err
	}
	return frame.ProtocolNamespace + "control/" + contract.Digest().String(), nil
}

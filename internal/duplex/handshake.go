// Package duplex shares bounded framing, call delivery and message shapes between process endpoints.
package duplex

import (
	"context"
	"encoding/json/jsontext"
	"fmt"
	"maps"

	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
	"github.com/Tangerg/frame/sdk/go/wire"
	"github.com/samber/lo"
)

type Phase uint8

type Stage struct {
	Before   Phase `json:"before"`
	Running  Phase `json:"running"`
	Complete Phase `json:"complete"`
}

// Startup names the legal transitions of a process unit. Each endpoint owns
// its live phase, including the interval while an author callback is running.
type Startup struct {
	Initial  Phase `json:"initial"`
	Prepare  Stage `json:"prepare"`
	Activate Stage `json:"activate"`
}

func UnitStartup() Startup {
	const (
		initial Phase = iota
		described
		preparing
		prepared
		activating
		active
	)
	return Startup{
		Initial:  initial,
		Prepare:  Stage{described, preparing, prepared},
		Activate: Stage{prepared, activating, active},
	}
}

type hello struct {
	Protocol      framevalue.Digest `json:"protocol"`
	MaxFrameBytes int64             `json:"maxFrameBytes"`
}

// description answers hello with the negotiated terms and the capability
// identities the unit was built against, keyed by export and import slot.
type description struct {
	hello
	Unit    string            `json:"unit"`
	Exports map[string]string `json:"exports"`
	Imports map[string]string `json:"imports"`
}

func DecodeHello(raw jsontext.Value) (int64, error) {
	var terms hello
	if err := DecodeRequest(raw, &terms); err != nil {
		return 0, err
	}
	if terms.Protocol != currentWire().Protocol || terms.MaxFrameBytes <= 0 {
		return 0, Mismatch()
	}
	return min(terms.MaxFrameBytes, int64(spec.MaxFrameBytes)), nil
}

func Describe(limit int64, unit frame.UnitID, exports, imports map[string]frame.Capability) (framevalue.JSON, error) {
	return framevalue.EncodeJSON(description{
		hello: hello{Protocol: currentWire().Protocol, MaxFrameBytes: limit}, Unit: string(unit),
		Exports: identities(exports), Imports: identities(imports)})
}

func identities(contracts map[string]frame.Capability) map[string]string {
	return lo.MapValues(contracts, func(contract frame.Capability, _ string) string { return contract.Identity().Digest().String() })
}

type offered struct {
	Handle        string             `json:"handle"`
	Source        frame.ExportRef    `json:"source"`
	ValueContract *frame.ContractRef `json:"valueContract,omitzero"`
}

func (g offered) validates(contract frame.Capability) bool {
	if !frame.ValidName(g.Handle) || g.Source.Validate() != nil {
		return false
	}
	ref := g.Source.Contract
	if ref.Kind == frame.PointKind && ref.Mode == frame.PortableMode {
		if g.ValueContract == nil {
			return false
		}
		ref = *g.ValueContract
	} else if g.ValueContract != nil {
		return false
	}
	return ref.Validate() == nil && ref.Mode == frame.PortableMode && ref.Kind == frame.ServiceKind && ref.Name == contract.Reference() && ref.Digest == contract.Identity().Digest()
}

type preparation struct {
	Imports map[string][]offered `json:"imports"`
}

// Acknowledged is the reply of an operation that returns no value.
var Acknowledged = lo.Must(framevalue.EncodeJSON(true))

var spec = wire.Current()

// DecodeImports verifies the complete offer before creating any callable handles.
func DecodeImports(raw jsontext.Value, contracts map[string]frame.Capability) (map[string][]offered, error) {
	var request preparation
	if err := DecodeRequest(raw, &request); err != nil {
		return nil, err
	}
	if request.Imports == nil || len(request.Imports) != len(contracts) {
		return nil, Mismatch()
	}
	for name, contract := range contracts {
		offers := request.Imports[name]
		if offers == nil {
			return nil, Mismatch()
		}
		for _, offer := range offers {
			if !offer.validates(contract) {
				return nil, Mismatch()
			}
		}
	}
	return request.Imports, nil
}

// Handshake keeps the exact expected reply and the private grants separate.
// The caller revalidates admission between negotiation and sending the grants.
type Handshake struct {
	expected description
	grants   preparation
}

func NewHandshake(unit frame.UnitID, limit int) Handshake {
	return Handshake{
		expected: description{hello: hello{Protocol: currentWire().Protocol, MaxFrameBytes: int64(limit)}, Unit: string(unit), Exports: map[string]string{}, Imports: map[string]string{}},
		grants:   preparation{Imports: map[string][]offered{}},
	}
}

func (h *Handshake) Export(name string, c frame.Capability) {
	h.expected.Exports[name] = c.Identity().Digest().String()
}

func (h *Handshake) Import(slot string, c frame.Capability, count int) {
	h.expected.Imports[slot] = c.Identity().Digest().String()
	h.grants.Imports[slot] = make([]offered, 0, count)
}

func (h *Handshake) Grant(slot, handle string, source frame.ExportRef, member *frame.ContractRef) {
	h.grants.Imports[slot] = append(h.grants.Imports[slot], offered{Handle: handle, Source: source, ValueContract: member})
}

func (h *Handshake) Negotiate(ctx context.Context, peer *Peer) error {
	expected := h.expected
	var actual description
	if err := peer.Request(ctx, spec.Methods.Hello, expected.hello, &actual); err != nil {
		return err
	}
	if actual.Protocol != expected.Protocol || actual.Unit != expected.Unit || actual.Exports == nil || actual.Imports == nil || !maps.Equal(actual.Exports, expected.Exports) || !maps.Equal(actual.Imports, expected.Imports) {
		return fmt.Errorf("%w: peer differs from declared unit", frame.ErrContractMismatch)
	}
	return peer.ReduceFrame(actual.MaxFrameBytes)
}

func (h *Handshake) Prepare(ctx context.Context, peer *Peer) error {
	return peer.Acknowledge(ctx, spec.Methods.Prepare, h.grants)
}

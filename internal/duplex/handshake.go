package duplex

import (
	"context"
	"encoding/json/jsontext"
	"fmt"
	"slices"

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
		Prepare:  Stage{Before: described, Running: preparing, Complete: prepared},
		Activate: Stage{Before: prepared, Running: activating, Complete: active},
	}
}

type hello struct {
	Protocol      framevalue.Digest `json:"protocol"`
	MaxFrameBytes int64             `json:"maxFrameBytes"`
}

type description struct {
	hello
	Unit    string            `json:"unit"`
	Exports map[string]string `json:"exports"`
	Imports map[string]string `json:"imports"`
}

const otherProtocol = "the Host and the plugin were built with different versions of the process protocol"

func DecodeHello(raw jsontext.Value) (int64, error) {
	var terms hello
	if err := DecodeRequest(raw, &terms); err != nil {
		return 0, err
	}
	if terms.Protocol != currentWire().Protocol {
		return 0, mismatch(otherProtocol)
	}
	if terms.MaxFrameBytes <= 0 {
		return 0, mismatch("maxFrameBytes is %d; it must be positive", terms.MaxFrameBytes)
	}
	return min(terms.MaxFrameBytes, int64(spec.MaxFrameBytes)), nil
}

func Describe(limit int64, unit frame.UnitID, exports, imports map[string]frame.Capability) (framevalue.JSON, error) {
	return framevalue.EncodeJSON(description{
		hello:   hello{Protocol: currentWire().Protocol, MaxFrameBytes: limit},
		Unit:    string(unit),
		Exports: identities(exports),
		Imports: identities(imports),
	})
}

func identities(contracts map[string]frame.Capability) map[string]string {
	return lo.MapValues(contracts, func(contract frame.Capability, _ string) string { return contract.Identity().Digest().String() })
}

type offered struct {
	Handle        string             `json:"handle"`
	Source        frame.ExportRef    `json:"source"`
	ValueContract *frame.ContractRef `json:"valueContract,omitzero"`
}

func (o offered) validates(contract frame.Capability) bool {
	if !frame.ValidName(o.Handle) || o.Source.Validate() != nil {
		return false
	}
	ref := o.Source.Contract
	if ref.Kind == frame.PointKind && ref.Mode == frame.PortableMode {
		if o.ValueContract == nil {
			return false
		}
		ref = *o.ValueContract
	} else if o.ValueContract != nil {
		return false
	}
	return ref.Validate() == nil && ref.Mode == frame.PortableMode && ref.Kind == frame.ServiceKind && ref.Name == contract.Reference() && ref.Digest == contract.Identity().Digest()
}

type preparation struct {
	Imports map[string][]offered `json:"imports"`
}

var Acknowledged = lo.Must(framevalue.EncodeJSON(true))

var spec = wire.Current()

func DecodeImports(raw jsontext.Value, contracts map[string]frame.Capability) (map[string][]offered, error) {
	var request preparation
	if err := DecodeRequest(raw, &request); err != nil {
		return nil, err
	}
	if len(request.Imports) != len(contracts) {
		return nil, mismatch("the Host offers %d imports, but the unit declares %d", len(request.Imports), len(contracts))
	}
	for name, contract := range contracts {
		offers := request.Imports[name]
		if offers == nil {
			return nil, mismatch("the Host does not offer import %q", name)
		}
		for _, offer := range offers {
			if !offer.validates(contract) {
				return nil, mismatch("the Host offers a provider for import %q that does not have contract %s", name, contract.Reference())
			}
		}
	}
	return request.Imports, nil
}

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
	if err := expected.admits(actual); err != nil {
		return err
	}
	return peer.ReduceFrame(actual.MaxFrameBytes)
}

func (d description) admits(served description) error {
	if served.Protocol != d.Protocol {
		return fmt.Errorf("%w: %s", frame.ErrContractMismatch, otherProtocol)
	}
	if served.Unit != d.Unit {
		return fmt.Errorf("%w: the process serves unit %q instead of unit %q", frame.ErrContractMismatch, served.Unit, d.Unit)
	}
	if names := differences(d.Exports, served.Exports); names != nil {
		return fmt.Errorf("%w: exports %q of unit %s are not the same in its declaration and in its process", frame.ErrContractMismatch, names, d.Unit)
	}
	if names := differences(d.Imports, served.Imports); names != nil {
		return fmt.Errorf("%w: imports %q of unit %s are not the same in its declaration and in its process", frame.ErrContractMismatch, names, d.Unit)
	}
	return nil
}

func differences(declared, served map[string]string) []string {
	var names []string
	for name, digest := range declared {
		if served[name] != digest {
			names = append(names, name)
		}
	}
	for name := range served {
		if _, known := declared[name]; !known {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names
}

func (h *Handshake) Prepare(ctx context.Context, peer *Peer) error {
	return peer.Acknowledge(ctx, spec.Methods.Prepare, h.grants)
}

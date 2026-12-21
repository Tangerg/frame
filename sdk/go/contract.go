package frame

import (
	"bytes"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"reflect"
	"slices"

	framevalue "github.com/Tangerg/frame/sdk/go/value"
	"github.com/samber/lo"
)

type ContractKind string

const (
	ServiceKind ContractKind = "service"
	PointKind   ContractKind = "point"
	EventKind   ContractKind = "event"
)

type ContractMode string

const (
	NativeMode   ContractMode = "native"
	PortableMode ContractMode = "portable"
)

func (ContractKind) JSONSchemaEnum() []string {
	return []string{string(ServiceKind), string(PointKind), string(EventKind)}
}
func (ContractMode) JSONSchemaEnum() []string {
	return []string{string(NativeMode), string(PortableMode)}
}

// ContractRef is a transport and persistence projection of a declaration. Its
// digest is derived from the original descriptor, not from implementation types.
type ContractRef struct {
	Name    string            `json:"name"`
	Version string            `json:"version"`
	Digest  framevalue.Digest `json:"digest"`
	Kind    ContractKind      `json:"kind"`
	Mode    ContractMode      `json:"mode"`
}

func (r ContractRef) Validate() error {
	if err := ValidateName("contract name", r.Name); err != nil {
		return err
	}
	if err := ValidateName("contract version", r.Version); err != nil {
		return err
	}
	if err := r.Digest.Validate(); err != nil {
		return fmt.Errorf("%w: contract digest: %w", ErrInvalid, err)
	}
	if !slices.Contains(r.Kind.JSONSchemaEnum(), string(r.Kind)) {
		return fmt.Errorf("%w: contract kind", ErrInvalid)
	}
	if !slices.Contains(r.Mode.JSONSchemaEnum(), string(r.Mode)) {
		return fmt.Errorf("%w: contract mode", ErrInvalid)
	}
	return nil
}

func (r ContractRef) String() string { return r.Name + "@" + r.Version }

// ContractKey groups declarations that must agree on one exact ContractRef.
// Native and portable implementations cannot independently claim that name.
type ContractKey struct {
	Kind    ContractKind
	Name    string
	Version string
}

func (r ContractRef) Key() ContractKey {
	return ContractKey{Kind: r.Kind, Name: r.Name, Version: r.Version}
}

type declaration struct {
	info       ContractInfo
	descriptor []byte
}

// Declaration holds a verified descriptor and any local Go type binding.
type Declaration interface {
	Ref() ContractRef
	Descriptor() []byte
	definition() *declaration
}

// ContractInfo describes a verified declaration without granting access to its
// backing descriptor. Only the returned copy belongs to the caller.
type ContractInfo struct {
	Ref                     ContractRef
	ValueContract           ContractRef
	Capability              Capability
	ValueType, MetadataType reflect.Type
	MetadataSchema          *framevalue.Schema
}

func InspectContract(token Declaration) (ContractInfo, error) {
	if lo.IsNil(token) {
		return ContractInfo{}, ErrInvalid
	}
	d := token.definition()
	if d == nil {
		return ContractInfo{}, ErrInvalid
	}
	info := d.info
	if info.MetadataSchema != nil {
		schema := *info.MetadataSchema
		info.MetadataSchema = &schema
	}
	return info, nil
}

type Contract[T any] struct{ *declaration }
type Point[M, V any] struct{ *declaration }
type Event[T any] struct{ *declaration }

func (d *declaration) definition() *declaration { return d }

func (d *declaration) Ref() ContractRef {
	if d == nil {
		return ContractRef{}
	}
	return d.info.Ref
}

// Descriptor returns the original identity document independently of its Go projection.
func (d *declaration) Descriptor() []byte {
	if d == nil {
		return nil
	}
	return bytes.Clone(d.descriptor)
}

// ValueContract identifies a portable Point's callable or data-value contract.
// A native Point binds V directly in its owning language and returns a zero ref.
func (p Point[M, V]) ValueContract() ContractRef {
	if p.declaration == nil {
		return ContractRef{}
	}
	return p.info.ValueContract
}

// PointDescriptor keeps membership metadata separate from the exact value
// contract. A callable service descriptor is never relabelled as a Point.
type PointDescriptor struct {
	Protocol      string         `json:"protocol"`
	Name          string         `json:"name"`
	Version       string         `json:"version"`
	Metadata      jsontext.Value `json:"metadata"`
	ValueContract ContractRef    `json:"valueContract"`
}

const PointProtocol = ProtocolNamespace + "point/1"

func pointDeclaration(ref ContractRef, descriptor []byte) (*declaration, error) {
	if err := ref.Validate(); err != nil {
		return nil, err
	}
	if err := framevalue.CheckDescriptor(descriptor); err != nil {
		return nil, err
	}
	if ref.Kind != PointKind || ref.Mode != PortableMode || framevalue.Hash(descriptor) != ref.Digest {
		return nil, ErrContractMismatch
	}
	var shape PointDescriptor
	if err := framevalue.DecodeValue(descriptor, &shape, "point"); err != nil {
		return nil, err
	}
	if shape.Protocol != PointProtocol || shape.Name != ref.Name || shape.Version != ref.Version {
		return nil, ErrContractMismatch
	}
	if err := shape.ValueContract.Validate(); err != nil {
		return nil, err
	}
	if shape.ValueContract.Kind != ServiceKind || shape.ValueContract.Mode != PortableMode {
		return nil, ErrContractMismatch
	}
	schema, err := framevalue.AdmitSchema(shape.Metadata)
	if err != nil {
		return nil, fmt.Errorf("point metadata: %w", err)
	}
	return &declaration{info: ContractInfo{Ref: ref, ValueContract: shape.ValueContract, MetadataSchema: &schema}, descriptor: bytes.Clone(descriptor)}, nil
}

func NewPortablePoint[M, V any](name, version string, metadataSchema []byte, value Contract[V]) (Point[M, V], error) {
	if value.declaration == nil || value.Ref().Mode != PortableMode {
		return Point[M, V]{}, ErrContractMismatch
	}
	if err := ValidateName("contract name", name); err != nil {
		return Point[M, V]{}, err
	}
	if err := ValidateName("contract version", version); err != nil {
		return Point[M, V]{}, err
	}
	if err := framevalue.CheckDescriptor(metadataSchema); err != nil {
		return Point[M, V]{}, err
	}
	shape := PointDescriptor{Protocol: PointProtocol, Name: name, Version: version, Metadata: bytes.Clone(metadataSchema), ValueContract: value.Ref()}
	identity, err := framevalue.EncodeJSON(shape)
	if err != nil {
		return Point[M, V]{}, err
	}
	ref := ContractRef{Name: name, Version: version, Digest: identity.Digest(), Kind: PointKind, Mode: PortableMode}
	return BindPoint[M, V](ref, identity.Bytes())
}

// nativeDescriptor is the identity document of a native contract. Language
// types are deliberately absent: they never change a contract's identity.
type nativeDescriptor struct {
	Name    string       `json:"name"`
	Version string       `json:"version"`
	Kind    ContractKind `json:"kind"`
	Mode    ContractMode `json:"mode"`
}

func nativeDeclaration(name, version string, kind ContractKind, valueType reflect.Type) (*declaration, error) {
	identity, err := framevalue.EncodeJSON(nativeDescriptor{Name: name, Version: version, Kind: kind, Mode: NativeMode})
	if err != nil {
		return nil, err
	}
	ref := ContractRef{Name: name, Version: version, Digest: identity.Digest(), Kind: kind, Mode: NativeMode}
	if err := ref.Validate(); err != nil {
		return nil, err
	}
	return &declaration{info: ContractInfo{Ref: ref, ValueType: valueType}, descriptor: identity.Bytes()}, nil
}

func NewContract[T any](name, version string) (Contract[T], error) {
	value, err := nativeDeclaration(name, version, ServiceKind, reflect.TypeFor[T]())
	return Contract[T]{declaration: value}, err
}

// NewPortableContract binds a published capability to its local implementation type.
// The owner supplies the contract version. Name and content identity come from the capability.
func NewPortableContract[T any](version string, capability Capability) (Contract[T], error) {
	if !capability.Valid() {
		return Contract[T]{}, ErrInvalid
	}
	captured := capability.IdentityModel()
	identity := captured.Identity()
	ref := ContractRef{Name: captured.Reference(), Version: version, Kind: ServiceKind, Mode: PortableMode, Digest: identity.Digest()}
	if err := ref.Validate(); err != nil {
		return Contract[T]{}, err
	}
	return Contract[T]{declaration: &declaration{
		info: ContractInfo{Ref: ref, Capability: captured, ValueType: reflect.TypeFor[T]()}, descriptor: identity.Bytes(),
	}}, nil
}

func NewPoint[M, V any](name, version string) (Point[M, V], error) {
	return typedPoint[M, V](nativeDeclaration(name, version, PointKind, nil))
}

func NewEvent[T any](name, version string) (Event[T], error) {
	value, err := nativeDeclaration(name, version, EventKind, reflect.TypeFor[T]())
	return Event[T]{declaration: value}, err
}

// ParseDeclaration verifies a published identity and descriptor without attaching a Go type.
// Its result can be registered in the same atomic batch as native declarations.
func ParseDeclaration(ref ContractRef, descriptor []byte) (Declaration, error) {
	definition, err := descriptorDeclaration(ref, descriptor)
	if err != nil {
		return nil, err
	}
	return definition, nil
}

func descriptorDeclaration(ref ContractRef, descriptor []byte) (*declaration, error) {
	if ref.Kind == PointKind && ref.Mode == PortableMode {
		return pointDeclaration(ref, descriptor)
	}
	if err := ref.Validate(); err != nil {
		return nil, err
	}
	if framevalue.Hash(descriptor) != ref.Digest {
		return nil, ErrContractMismatch
	}
	if err := framevalue.CheckDescriptor(descriptor); err != nil {
		return nil, errors.Join(ErrContractMismatch, err)
	}
	if ref.Mode == NativeMode {
		native, err := nativeDeclaration(ref.Name, ref.Version, ref.Kind, nil)
		if err != nil {
			return nil, err
		}
		if native.info.Ref != ref {
			return nil, ErrContractMismatch
		}
		return native, nil
	}
	definition := &declaration{info: ContractInfo{Ref: ref}, descriptor: bytes.Clone(descriptor)}
	if ref.Kind != ServiceKind || bytes.TrimSpace(descriptor)[0] != '{' {
		return definition, nil
	}
	var header struct {
		Protocol string `json:"protocol"`
	}
	if err := json.Unmarshal(descriptor, &header); err != nil {
		return nil, errors.Join(ErrContractMismatch, err)
	}
	if header.Protocol != CapabilityProtocol {
		return definition, nil
	}
	capability, err := ParseCapability(descriptor)
	if err != nil {
		return nil, errors.Join(ErrContractMismatch, err)
	}
	if capability.Reference() != ref.Name || capability.Identity().Digest() != ref.Digest {
		return nil, ErrContractMismatch
	}
	definition.info.Capability = capability
	return definition, nil
}

// NewDescriptorContract binds a published portable descriptor to its local
// type and derives the contract identity from those exact bytes. A received
// ContractRef goes through BindContract, which verifies the claimed identity.
func NewDescriptorContract[T any](name, version string, descriptor []byte) (Contract[T], error) {
	return BindContract[T](ContractRef{Name: name, Version: version, Digest: framevalue.Hash(descriptor), Kind: ServiceKind, Mode: PortableMode}, descriptor)
}

// BindContract uses an already published portable descriptor. Local types do
// not derive another identity or alter the original contract's validation.
func BindContract[T any](ref ContractRef, descriptor []byte) (Contract[T], error) {
	if ref.Kind != ServiceKind || ref.Mode != PortableMode {
		return Contract[T]{}, ErrContractMismatch
	}
	definition, err := descriptorDeclaration(ref, descriptor)
	if err != nil {
		return Contract[T]{}, err
	}
	definition.info.ValueType = reflect.TypeFor[T]()
	return Contract[T]{declaration: definition}, nil
}

func BindPoint[M, V any](ref ContractRef, descriptor []byte) (Point[M, V], error) {
	return typedPoint[M, V](pointDeclaration(ref, descriptor))
}

func typedPoint[M, V any](definition *declaration, err error) (Point[M, V], error) {
	if err != nil {
		return Point[M, V]{}, err
	}
	metadataType := reflect.TypeFor[M]()
	if err := framevalue.ValidateType(metadataType); err != nil {
		return Point[M, V]{}, fmt.Errorf("%w: point metadata projection: %w", ErrContractMismatch, err)
	}
	definition.info.ValueType = reflect.TypeFor[V]()
	definition.info.MetadataType = metadataType
	return Point[M, V]{declaration: definition}, nil
}

package frame

import (
	"fmt"
	"slices"
	"strings"

	framevalue "github.com/Tangerg/frame/sdk/go/value"
)

const MaxCapabilityMethods = 256

type CapabilityDescriptor struct {
	Protocol  string             `json:"protocol"`
	Reference string             `json:"reference"`
	Methods   []MethodDescriptor `json:"methods"`
}

// Capability describes a portable service as a set of methods. Descriptions
// are not part of its identity.
type Capability struct {
	reference string
	methods   []Method
	identity  framevalue.JSON
}

// NewCapability checks the descriptor budget with every method description
// included.
func NewCapability(reference string, methods ...Method) (Capability, error) {
	if err := checkCapability(reference, len(methods)); err != nil {
		return Capability{}, err
	}
	for _, method := range methods {
		if !method.Valid() {
			return Capability{}, fmt.Errorf("%w: a method of capability %s is a zero value", ErrInvalid, reference)
		}
	}
	c := Capability{reference: reference, methods: slices.Clone(methods)}
	if err := framevalue.CheckDescriptorValue(c.descriptor()); err != nil {
		return Capability{}, err
	}
	return c.publish()
}

func ParseCapability(data []byte) (Capability, error) {
	if err := framevalue.CheckDescriptor(data); err != nil {
		return Capability{}, err
	}
	var descriptor CapabilityDescriptor
	if err := framevalue.DecodeValue(data, &descriptor, "capability"); err != nil {
		return Capability{}, err
	}
	if err := descriptor.checkHeader(); err != nil {
		return Capability{}, err
	}
	return descriptor.compile()
}

func checkCapability(reference string, count int) error {
	if err := ValidateName("capability reference", reference); err != nil {
		return err
	}
	if count == 0 {
		return fmt.Errorf("%w: capability %s has no methods", ErrInvalid, reference)
	}
	if count > MaxCapabilityMethods {
		return framevalue.NewLimitError("the number of methods", MaxCapabilityMethods)
	}
	return nil
}

func (d CapabilityDescriptor) checkHeader() error {
	if d.Protocol != CapabilityProtocol {
		return fmt.Errorf("%w: capability %.64q has the protocol %.64q, not %s", ErrInvalid, d.Reference, d.Protocol, CapabilityProtocol)
	}
	return checkCapability(d.Reference, len(d.Methods))
}

func AdmitCapability(descriptor CapabilityDescriptor) (Capability, error) {
	if err := descriptor.checkHeader(); err != nil {
		return Capability{}, err
	}
	for _, method := range descriptor.Methods {
		if err := method.checkRawFields(); err != nil {
			return Capability{}, err
		}
	}
	if err := framevalue.CheckDescriptorValue(descriptor); err != nil {
		return Capability{}, err
	}
	return descriptor.compile()
}

func (d CapabilityDescriptor) compile() (Capability, error) {
	c := Capability{reference: d.Reference, methods: make([]Method, len(d.Methods))}
	schemas := make(methodSchemas)
	for i, descriptor := range d.Methods {
		if err := descriptor.checkHeader(); err != nil {
			return Capability{}, err
		}
		method, err := descriptor.compile(schemas)
		if err != nil {
			return Capability{}, err
		}
		c.methods[i] = method
	}
	return c.publish()
}

func (c Capability) publish() (Capability, error) {
	slices.SortFunc(c.methods, func(a, b Method) int { return strings.Compare(a.Name(), b.Name()) })
	for i := 1; i < len(c.methods); i++ {
		if c.methods[i-1].Name() == c.methods[i].Name() {
			return Capability{}, fmt.Errorf("%w: capability %s has two methods named %s", ErrInvalid, c.reference, c.methods[i].Name())
		}
	}
	canonical, err := framevalue.EncodeJSON(c.IdentityModel().descriptor())
	if err != nil {
		return Capability{}, err
	}
	c.identity = canonical
	return c, nil
}

func (c Capability) IdentityModel() Capability {
	c.methods = slices.Clone(c.methods)
	for i := range c.methods {
		c.methods[i].description = ""
	}
	return c
}

func (c Capability) descriptor() CapabilityDescriptor {
	d := CapabilityDescriptor{Protocol: CapabilityProtocol, Reference: c.reference, Methods: make([]MethodDescriptor, len(c.methods))}
	for i, method := range c.methods {
		d.Methods[i] = method.descriptorWithProse()
	}
	return d
}

func (c Capability) Descriptor() CapabilityDescriptor {
	d := c.descriptor()
	for i := range d.Methods {
		d.Methods[i] = d.Methods[i].clone()
	}
	return d
}

func (c Capability) Valid() bool               { return c.identity.Validate() == nil }
func (c Capability) Reference() string         { return c.reference }
func (c Capability) Identity() framevalue.JSON { return c.identity }
func (c Capability) Methods() []Method         { return slices.Clone(c.methods) }

func (c Capability) Method(name string) (Method, bool) {
	i, ok := slices.BinarySearchFunc(c.methods, name, func(m Method, name string) int { return strings.Compare(m.Name(), name) })
	if !ok {
		return Method{}, false
	}
	return c.methods[i], true
}

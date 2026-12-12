package frame

import (
	"errors"
	"slices"
	"strings"

	"github.com/Tangerg/frame/sdk/go/value"
)

const MaxCapabilityMethods = 256

type CapabilityDescriptor struct {
	Protocol  string             `json:"protocol"`
	Reference string             `json:"reference"`
	Methods   []MethodDescriptor `json:"methods"`
}

// Producer identity, execution location and availability cannot change the
// consumer's required semantics; those facts belong to the concrete binding.
type Capability struct {
	reference string
	methods   []Method
	identity  value.JSON
}

// NewCapability composes already admitted methods. The complete publication,
// including descriptions, must still fit the descriptor budget.
func NewCapability(reference string, methods ...Method) (Capability, error) {
	if err := checkCapability(reference, len(methods)); err != nil {
		return Capability{}, err
	}
	for _, method := range methods {
		if !method.Valid() {
			return Capability{}, ErrInvalid
		}
	}
	c := Capability{reference: reference, methods: slices.Clone(methods)}
	if err := value.CheckDescriptorValue(c.descriptor()); err != nil {
		return Capability{}, err
	}
	return c.publish()
}

func ParseCapability(data []byte) (Capability, error) {
	if err := value.CheckDescriptor(data); err != nil {
		return Capability{}, err
	}
	var descriptor CapabilityDescriptor
	if err := value.DecodeValue(data, &descriptor, "capability"); err != nil {
		return Capability{}, err
	}
	return AdmitCapability(descriptor)
}

func checkCapability(reference string, count int) error {
	if !ValidName(reference) {
		return errors.New("frame: bounded reference is required")
	}
	if count == 0 {
		return errors.New("frame: required methods are missing")
	}
	if count > MaxCapabilityMethods {
		return value.NewLimitError("capability methods", MaxCapabilityMethods)
	}
	return nil
}

func AdmitCapability(descriptor CapabilityDescriptor) (Capability, error) {
	if descriptor.Protocol != CapabilityProtocol {
		return Capability{}, errors.New("frame: current protocol is required")
	}
	if err := checkCapability(descriptor.Reference, len(descriptor.Methods)); err != nil {
		return Capability{}, err
	}
	for _, method := range descriptor.Methods {
		if err := method.checkRawFields(); err != nil {
			return Capability{}, err
		}
	}
	if err := value.CheckDescriptorValue(descriptor); err != nil {
		return Capability{}, err
	}
	c := Capability{reference: descriptor.Reference, methods: make([]Method, len(descriptor.Methods))}
	for i, descriptor := range descriptor.Methods {
		if err := descriptor.checkHeader(); err != nil {
			return Capability{}, err
		}
		method, err := descriptor.compile()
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
			return Capability{}, errors.New("frame: duplicate required method")
		}
	}
	canonical, err := value.EncodeJSON(c.IdentityModel().descriptor())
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

func (c Capability) Valid() bool          { return c.identity.Validate() == nil }
func (c Capability) Reference() string    { return c.reference }
func (c Capability) Identity() value.JSON { return c.identity }
func (c Capability) Methods() []Method    { return slices.Clone(c.methods) }

func (c Capability) Method(name string) (Method, bool) {
	i, ok := slices.BinarySearchFunc(c.methods, name, func(m Method, name string) int { return strings.Compare(m.Name(), name) })
	if !ok {
		return Method{}, false
	}
	return c.methods[i], true
}

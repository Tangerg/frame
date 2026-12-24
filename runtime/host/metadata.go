package host

import (
	"fmt"
	"reflect"

	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
)

// PreparedMetadata keeps validated metadata as the JSON that arrived, because
// decoding it into a Go type can lose parts of it.
type PreparedMetadata struct {
	contract       frame.ContractRef
	projectionType reflect.Type
	value          framevalue.JSON
}

func (m PreparedMetadata) JSON() framevalue.JSON { return m.value }

func (m PreparedMetadata) forContract(definition *registeredContract) (framevalue.JSON, error) {
	if m.contract != definition.Ref || m.projectionType != definition.MetadataType {
		return framevalue.JSON{}, fmt.Errorf("%w: the metadata was prepared for %s, not %s", frame.ErrContractMismatch, m.contract, definition.Ref)
	}
	return m.value, nil
}

func readMetadata[M any](document framevalue.JSON) (M, error) {
	if reflect.TypeFor[M]() == reflect.TypeFor[framevalue.JSON]() {
		return any(document).(M), nil
	}
	var decoded M
	err := document.Decode(&decoded)
	return decoded, err
}

func (c *registeredContract) validateMetadata(value framevalue.JSON) error {
	if err := value.Validate(); err != nil {
		return err
	}
	if c.MetadataSchema != nil {
		if err := c.MetadataSchema.ValidateJSON(value); err != nil {
			return fmt.Errorf("point metadata: %w", err)
		}
	}
	metadataType := c.MetadataType
	if metadataType == nil || metadataType == reflect.TypeFor[framevalue.JSON]() {
		return nil
	}
	destination := reflect.New(metadataType)
	return framevalue.DecodeValue(value.Bytes(), destination.Interface(), "metadata")
}

func (c *registeredContract) prepareMetadata(input any) (framevalue.JSON, error) {
	if prepared, ok := input.(PreparedMetadata); ok {
		return prepared.forContract(c)
	}
	document, ok := input.(framevalue.JSON)
	if !ok {
		var err error
		document, err = framevalue.EncodeJSON(input)
		if err != nil {
			return framevalue.JSON{}, fmt.Errorf("%w: encode point metadata: %w", frame.ErrInvalid, err)
		}
	}
	if err := c.validateMetadata(document); err != nil {
		return framevalue.JSON{}, err
	}
	return document, nil
}

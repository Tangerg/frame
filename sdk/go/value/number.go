package value

import (
	jsonv1 "encoding/json"
	"encoding/json/jsontext"
	"errors"
)

// Number keeps the original spelling of a JSON number.
type Number struct{ document JSON }

func ParseNumber(data []byte) (Number, error) {
	document, err := ParseJSON(data)
	if err != nil {
		return Number{}, err
	}
	if document.unsafeView().Kind() != '0' {
		return Number{}, errors.New("value: the JSON value is not a number")
	}
	return Number{document: document}, nil
}

func (n Number) String() string               { return n.document.String() }
func (n Number) MarshalJSON() ([]byte, error) { return n.document.MarshalJSON() }

func (n Number) MarshalJSONTo(encoder *jsontext.Encoder) error {
	return n.document.MarshalJSONTo(encoder)
}

func (n *Number) UnmarshalJSON(data []byte) error {
	parsed, err := ParseNumber(data)
	if err != nil {
		return err
	}
	*n = parsed
	return nil
}

func (Number) JSONSchemaModel() any { return jsonv1.Number("0") }

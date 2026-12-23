package value

import (
	jsonv1 "encoding/json"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"errors"
	"unsafe"
)

const Null = "null"

// JSON is one formatted document. The order of its members and the escaping
// of its strings do not change its identity, but the spelling of its numbers
// does. The zero value means no document.
type JSON struct{ document string }

func ParseJSON(data []byte) (JSON, error) {
	return formatJSON(nil, data)
}

func formatJSON(owned, data []byte) (JSON, error) {
	formatted, err := jsontext.AppendFormat(owned, data, jsontext.ReorderRawObjects(true))
	if err != nil {
		return JSON{}, err
	}
	return JSON{document: unsafe.String(unsafe.SliceData(formatted), len(formatted))}, nil
}

func (j JSON) unsafeView() jsontext.Value {
	return unsafe.Slice(unsafe.StringData(j.document), len(j.document))
}

func EncodeJSON[T any](value T) (JSON, error) {
	data, err := json.Marshal(value)
	if err != nil {
		return JSON{}, err
	}
	return formatJSON(data[:0], data)
}

func (j JSON) Validate() error {
	if j.document == "" {
		return errors.New("value: admitted JSON value is required")
	}
	return nil
}

// Decode applies DecodeValue to the document.
func (j JSON) Decode(dst any) error {
	if err := j.Validate(); err != nil {
		return err
	}
	return DecodeValue(j.Bytes(), dst, "value")
}

func (j JSON) String() string        { return j.document }
func (j JSON) Bytes() jsontext.Value { return []byte(j.document) }

func (j JSON) Digest() Digest {
	if j.document == "" {
		return Digest{}
	}
	return Hash(j.unsafeView())
}

func (j JSON) MarshalJSON() ([]byte, error) {
	if err := j.Validate(); err != nil {
		return nil, err
	}
	return []byte(j.document), nil
}

func (j JSON) MarshalJSONTo(encoder *jsontext.Encoder) error {
	if err := j.Validate(); err != nil {
		return err
	}
	options := encoder.Options()
	ints, _ := json.GetOption(options, jsontext.CanonicalizeRawInts)
	floats, _ := json.GetOption(options, jsontext.CanonicalizeRawFloats)
	if ints || floats {
		return json.MarshalEncode(encoder, j.unsafeView(), json.WithMarshalers(nil),
			jsontext.CanonicalizeRawInts(false), jsontext.CanonicalizeRawFloats(false))
	}
	return encoder.WriteValue(j.unsafeView())
}

func (j *JSON) UnmarshalJSON(data []byte) error {
	value, err := ParseJSON(data)
	if err != nil {
		return err
	}
	*j = value
	return nil
}

func (JSON) JSONSchemaModel() any { return jsonv1.RawMessage{} }

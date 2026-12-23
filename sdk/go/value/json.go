package value

import (
	jsonv1 "encoding/json"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"errors"
	"unsafe"
)

// Null is the JSON null document; wire owners compare against this spelling
// instead of repeating the literal.
const Null = "null"

// JSON retains the admitted document. Object order and spelling do not change
// identity, but numeric lexemes do. Its zero value represents absence.
type JSON struct{ document string }

func ParseJSON(data []byte) (JSON, error) {
	return formatJSON(nil, data)
}

// formatJSON adopts the formatted buffer as the document. No other owner can
// reach dst, so the string is immutable without another copy of the payload.
func formatJSON(dst, data []byte) (JSON, error) {
	formatted, err := jsontext.AppendFormat(dst, data, jsontext.ReorderRawObjects(true))
	if err != nil {
		return JSON{}, err
	}
	return JSON{document: unsafe.String(unsafe.SliceData(formatted), len(formatted))}, nil
}

// view lends the immutable document to a reader that neither mutates nor
// retains it. A foreign codec gives no such guarantee and receives Bytes.
func (j JSON) view() jsontext.Value {
	return unsafe.Slice(unsafe.StringData(j.document), len(j.document))
}

func EncodeJSON[T any](value T) (JSON, error) {
	data, err := json.Marshal(value)
	if err != nil {
		return JSON{}, err
	}
	// Marshal owns this buffer. ParseJSON must preserve its caller's bytes.
	return formatJSON(data[:0], data)
}

func (j JSON) Validate() error {
	if j.document == "" {
		return errors.New("value: admitted JSON value is required")
	}
	return nil
}

// Decode admits the document into a fresh value of dst's wire model under the
// same shape, number and unknown-member policy as every Frame codec, so a
// consumer never restates that policy beside the admitted value.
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
	return Hash(j.view())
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
	// Canonicalizing through float64 would change numeric identity. Keep the
	// ordinary write on the borrowed buffer and scope overrides to this value.
	options := encoder.Options()
	ints, _ := json.GetOption(options, jsontext.CanonicalizeRawInts)
	floats, _ := json.GetOption(options, jsontext.CanonicalizeRawFloats)
	if ints || floats {
		return json.MarshalEncode(encoder, j.view(), json.WithMarshalers(nil),
			jsontext.CanonicalizeRawInts(false), jsontext.CanonicalizeRawFloats(false))
	}
	return encoder.WriteValue(j.view())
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

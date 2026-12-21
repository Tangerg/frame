package value

import (
	jsonv1 "encoding/json"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"errors"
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

func formatJSON(dst, data []byte) (JSON, error) {
	formatted, err := jsontext.AppendFormat(dst, data, jsontext.ReorderRawObjects(true))
	if err != nil {
		return JSON{}, err
	}
	return JSON{document: string(formatted)}, nil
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
	return Hash([]byte(j.document))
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
		return json.MarshalEncode(encoder, j.Bytes(), json.WithMarshalers(nil),
			jsontext.CanonicalizeRawInts(false), jsontext.CanonicalizeRawFloats(false))
	}
	return encoder.WriteValue(j.Bytes())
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

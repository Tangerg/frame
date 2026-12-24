# Portable values

Package `value` defines the JSON that portable contracts exchange: which Go types
and schemas a contract can use, and exact documents, numbers and digests. The Node
SDK follows the same rules.

## Go types

A portable type has exactly one JSON form. `ValidateType` checks a type, and
`SchemaFor` returns its schema.

| Go type | JSON |
| --- | --- |
| Booleans, strings, integers and floats | The matching JSON type. |
| Structs, slices, arrays, and maps with string keys | Objects and arrays. |
| Byte slices and byte arrays | Base64 text. |
| `time.Time` | RFC 3339 text. |
| A type with `MarshalText` and `UnmarshalText` | A string. |
| A type with its own JSON methods | The JSON of the value that its `JSONSchemaModel` method returns. |
| A string type with a `JSONSchemaEnum` method | One of the returned strings. |
| `JSON`, `any` | Any document. |
| `Number` | A number with its exact spelling. |

- A field with `omitzero` or `omitempty` is optional. Every other field is
  required.
- A pointer to an ordinary type means that the field can be missing. It never means
  `null`.
- Only `JSON` and `any` hold `null`. To tell a missing value from `null`, use
  `JSON` with `omitzero` and without a pointer.
- `jsonschema` tags can restrict a field, for example with `minimum=1`. They cannot
  change its type.
- The methods `JSONSchemaModel` and `JSONSchemaEnum` need value receivers and must
  always return the same.
- A type that embeds `JSON` or `Number` inherits its `MarshalJSONTo`, and Go prefers
  that to a `MarshalJSON` of the type. Use a named field instead.

## Decode

`DecodeValue` and `JSON.Decode` accept only a document that has the exact shape of
the type. An unknown or missing member is refused with a `ShapeError`, whose
`JSONPointer` tells where. The destination then stays unchanged.

An integer accepts other spellings of the same number, such as `1.0` and `1e0`. A
number in an `any` becomes a `json.Number`, so that it loses no digits.

## Schemas

`AdmitSchema` accepts JSON Schema draft 2020-12 with these keywords and refuses
every other keyword:

| Subject | Keywords |
| --- | --- |
| Any value | `type`, `enum`, `const` |
| Numbers | `minimum`, `maximum`, `exclusiveMinimum`, `exclusiveMaximum`, `multipleOf` |
| Strings | `minLength`, `maxLength`, `pattern`, `format` |
| Arrays | `items`, `contains`, `minItems`, `maxItems`, `uniqueItems` |
| Objects | `properties`, `required`, `additionalProperties`, `patternProperties`, `propertyNames`, `minProperties`, `maxProperties` |
| Combinations | `allOf`, `anyOf`, `oneOf`, `not`, `if`, `then`, `else` |
| References | `$ref` to a place in the same document, `$defs`, `definitions` |
| Notes, which check nothing | `$schema`, `$comment`, `title`, `description`, `default`, `examples`, `readOnly`, `writeOnly`, `deprecated`, `contentEncoding`, `contentMediaType` |

- `format` is checked. The formats are `date`, `time`, `date-time`, `uuid`,
  `json-pointer`, `relative-json-pointer`, `base64`, `media-type` and
  `resource-uri`, which is an absolute URI that can contain unescaped Unicode text.
- A `pattern` consists of characters, classes such as `[a-z]` and `\d`, `^`, `$`,
  `\b`, `\B` and fixed repetitions such as `{8}`. It cannot contain `*`, `+`, `?`,
  `|`, groups or `{1,3}`. Use `minLength` and `maxLength` for a variable length.

`Schema.Matches` tells whether a document fits, and `Schema.Validate` also tells
why not. Both report invalid JSON and exceeded limits as errors.
`IsSchemaMismatch` recognizes a document that only does not fit.

## Documents and digests

A `JSON` is an immutable document, and `JSON.Digest` identifies its content. The
order of members and the escaping of strings do not change the digest. The
spelling of numbers does: `1` and `1.0` differ.

## Limits

| Limit | Value |
| --- | --- |
| Contract descriptor or schema | 1 MiB, 16,384 values, 1,024 references |
| Depth of a document | 64 |
| Text of a number | 1,024 bytes, exponent up to 4,096 |
| Text of a pattern | 512 bytes, repetition up to 256 |

`PortableLimits` returns all limits, including those on the work of a validation.
An exceeded limit is an `ErrLimit`.

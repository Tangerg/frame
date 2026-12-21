# Portable values

`value` owns immutable JSON identity, exact numbers, Go codec models, schema
admission and bounded validation. It is independent of Hosts, execution adapters,
filesystem state and networks. Schemas and decoding share one codec/type model;
a language projection cannot widen the published predicate.

`ParseJSON` captures one JSON document. `EncodeJSON` captures a Go value through
its admitted codec. `SchemaFor` derives a schema from that same model;
`AdmitSchema` checks and compiles an explicit schema. `ProjectStringEnums`
exposes enum projections for consumers such as `contractgen`.
`PortableLimits`, `ProfileSchema`, `ProfilePatternSyntax` and
`ProfileStringFormats` supply the data-language profile that Frame projects to
the Node SDK. The shared admission corpus lives in `testdata`.

`DecodeValue` checks the complete wire shape before invoking custom codecs.
On a shape refusal, inspect `ShapeError.JSONPointer` as a `jsontext.Pointer`.
An empty pointer addresses the root, `/` an empty key, and `/items/0/a~1b` the
member named `a/b` on the first item. The decoder owns the location. Use
`AppendToken`, `Tokens` and `IsValid` for pointer operations and
`ParseSchemaReference` to read a local schema fragment.

The admitted Go type selects numeric decoding once. Empty interfaces,
including defined ones, receive `encoding/json.Number` with the original
lexeme. Floating-point fields use the token's target precision for range
checks before decoding. Defined integers accept the same exact decimal and
exponent spellings as built-in integers. When encoding with `encoding/json/v2`,
`JSON` and `Number` preserve their numeric lexemes even inside an encoder
that canonicalizes other raw numbers.

If a type embeds `JSON` or `Number` and customizes encoding, implement
`MarshalJSONTo` on that type. Go's JSON v2 encoder prefers the promoted
`MarshalJSONTo` method over a custom `MarshalJSON` method. A named field
keeps the wrapper's codec independent of the embedded value's methods.

Validation checks the complete document and its work budgets first.
An unconditional schema or a matching JSON kind can settle a type-only
contract without building a value tree. A root number and numeric array
items share the same interval check when type and bounds are the only
assertions. Only strictly separated bounds can prove a match after rounding.
The compiled schema handles ties, overflow, ambiguous integers and errors
at their original paths.

Use `Schema.Matches` for membership decisions. A rejected value returns
`false, nil`. Invalid JSON and budget failures return an error. Use
`Schema.Validate` for diagnostics and `IsSchemaMismatch` to recognize a
rejection through wrapping. Diagnostics expose no mutable validator state.

The `base64` format enforces the alphabet and padding of Go's JSON byte codec.
`contentEncoding` alone is an annotation. `media-type` validates a complete
MIME declaration, including its parameters, without rewriting the value.

The `resource-uri` string format identifies an absolute resource without URL
resolution, normalization or network access. It preserves Unicode paths and
opaque identifiers. The Scope JSON Schema package supplies its grammar. Both
runtimes validate IPv6 literals and numeric ports, require hosts for HTTP(S),
WS(S) and FTP, and reject credentials and ports on file identifiers. This
format grants no permission to access the resource.

Floats, plain byte sequences, `time.Time` and Scope's `jsonschema.Schema` cross
with the standard encodings the schema derivation publishes: numbers within the
float range, base64 text, RFC 3339 text and schema documents. A float or byte
value is refused by the same decoding it would receive; the time and schema
codecs own their finer refusals, as an explicit codec does.

A type that encodes and decodes as text crosses as a JSON string and needs no
declared model; a value-receiver `JSONSchemaModel` can still narrow that string.
Any other custom codec supplies both JSON directions and a value-receiver
`JSONSchemaModel`.

`JSONSchemaModel` and `JSONSchemaEnum` declare properties of a Go type.
Keep their results stable across calls, including calls by the JSON Schema
reflector. `EncodingOf(t)` returns the admitted `Model` and a detached `Enum`
for use by generators. A nil enum imposes no membership restriction. A
non-nil empty enum admits no strings.

JSON field declarations own presence and representation. Schema tags can narrow
values, including requiring an otherwise optional field; tags that replace a
field's encoding are refused before publication. Pointers represent omission.
Use opaque JSON for nullable material. An optional opaque field with `omitzero`
uses its value form: a pointer or interface would collapse decoded null into
absence. `omitempty` intentionally omits JSON null. Named or plain string map keys
cannot carry custom codecs; schema derivation cannot project those constraints
onto property names.

Callable identity, method kinds, commands and service implementations belong to
the `github.com/Tangerg/frame/sdk/go` package, named `frame`. They use these
value guarantees independently of execution context.

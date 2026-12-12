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

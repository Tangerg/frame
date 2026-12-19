# Published contract projections

## Compatibility diff

```sh
frame contract diff --before published.json --after candidate.json
```

The report lists exact digests and method or schema edits (property paths,
required fields, enums, bounds) from the original caller's perspective: a
provider must accept every original input and original consumers must accept
everything the new provider returns or emits. Finite enum and const sets and
simple flat bounds are proven in that direction; other changes, or a validation
budget that prevents a decision, report `needs_review`. Method removal, call kind
changes and adding or removing a stream are breaking. `shape_compatible` covers
declared values only: deployment still uses the exact digest and application
policy.

`DiffEdit.Path` and `value.StringEnumeration.Pointer` use `jsontext.Pointer`.
Their JSON representation is an RFC 6901 string. Append each original name
with `AppendToken` so a slash or tilde still identifies a single member.

## Generation

Descriptor paths must name regular files. For piped input, use `-` on the
command line or `contractgen.StandardInput` in Go. The byte budget applies to
the complete stream, including input redirected from a file.

`Generate` reads one admitted portable descriptor, which stays the callable
authority. Its schema bundle and Go and TypeScript types are consumer projections
that cannot express every format, numeric or cross-field predicate, so inputs,
chunks and outputs are still validated by the admitted method. Invalid
descriptors, package names or prefixes and conflicting destinations return
`frame.ErrInvalid` before publication; filesystem failures keep their causes.
`GenerateConfig.Decode` lets a host return a `Publication` supplying the
published descriptor, identity and metadata while the service supplies method
shapes.

Hosts that already publish their own descriptor can call
`TypeScriptDeclarations` with the admitted service. It returns the same
TypeScript method types without emitting runtime constants or requiring an
intermediate file. The host still binds and validates with the published service.

Local JSON Pointer references, escaped names, nested subschemas and recursion
resolve into one projection graph shared by both renderers. Each method schema
keeps its own document scope, so equal definition names in different documents
never merge; ambiguous type names include their method frame. Missing
`additionalProperties` is open. A referenced node keeps one Go type in direct and
`$ref` positions.

## Go projections

- Every JSON `number` and `integer` uses `value.Number`, because machine types
  cannot keep spellings such as `-0`, `1.0`, `1e0` or large exponents. Construct
  one with `value.ParseNumber`; the zero value is absence. Bounds stay in the
  descriptor.
- Closed objects get typed fields when names fit Go's struct encoding; open or
  mixed objects keep exact JSON members. Unions and other shapes without a
  faithful structure keep an owned `value.JSON`, including nullable fields.
- Nullability belongs to the encoding model, so typed authors omit
  `jsonschema:"nullable"`. An optional opaque field uses its value form: a
  pointer or interface with `omitzero` would collapse null into absence and is
  refused. References to generated structs are pointers so recursion works.
- String formats stay strings; `time.Time` would lose precision or reject valid
  values.
- Finite string vocabularies are filtered against every predicate in their
  document scope and generate enum constants exposing `JSONSchemaEnum`. An
  unproven vocabulary stays open; an empty one becomes TypeScript `never`.

## TypeScript projections

TypeScript uses the SDK's `JSONNumber` and explicit index signatures; composition
keeps base and branch constraints and arrays use generic syntax so intersections
keep their meaning. Each renderer owns its namespace and suffixes colliding names
deterministically. Method dictionaries use computed own keys, so `__proto__` stays
an ordinary method. Projected names never change the descriptor or its digest.

The tests compile generated Go and TypeScript consumers; run `npm ci` first.

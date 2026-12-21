# Frame Node process SDK

`serve({ id, imports, exports, setup })` binds a unit's handlers to standard
input and output. The peer owns both streams for the session and closes them at
EOF or shutdown; stdout carries only Frame frames and diagnostics go to stderr.
See `examples/document-indexer` for a process with two imports and no exports.

## Units and lifecycle

A `Capability` checks the application's portable descriptor, derives its exact
identity and validates calls in both directions. Pass a literal descriptor for
inferred method types or the published JSON text for a dynamic capability.
Text uses the portable byte limit and exact JSON numbers. A dynamic descriptor
cannot declare a narrower static contract.
Each import is a frozen binding to the host-selected export. Every member of
a `collection` also carries its exact `source: ExportRef`. For a point member,
`source.contract` identifies the point. The client uses the registered
service contract. The grant handle stays private to the session.
Preparation may acquire resources and register
activation; activation may call imports and start owned work; incoming calls
require completed activation. The owning Lifetime joins started work on closure,
and a lost response never authorizes a new business operation.

Preparation and activation acknowledge only after their callbacks finish with
uncancelled work and an open Lifetime; closing during a callback cannot produce
success or reopen the unit. A failed callback starts retirement and the close
request joins it.

`serve` captures the setup method with its receiver (including private-field
classes). `Capability.implement` captures and freezes a handler table with the
exact method set, which is also the receiver for remote invocation, so later
mutation cannot replace an admitted handler.

## Schemas

`value.ProfileSchema` defines the dialect, keywords, value shapes and traversal
edges. Node compiles the admitted graph against the generated profile.
Validation reads a private capture with prototype-free records, so only own
members satisfy object constraints and the caller's values stay unchanged.

- Each caller value is captured once by a bounded traversal. Descriptor checks,
  compilation, identity, transport encoding and handler delivery all use that
  capture; `admitInput`, `admitOutput`, `admitChunk` and `admitInvocation` return
  it. Array budgets count every index, including holes.
- Local references resolve once to node indexes in the admitted graph.
  For each value, references and composition share the verdict for each node.
  Only descent into a child value adds a call frame. Recursive references must
  consume instance depth.
- `enum` tests membership; repeated equivalent entries are admissible and keep
  their order and numeric spellings in the identity. Size constraints accept
  integers in the profile's exact range, keeping their original text.
- The generated profile lists the formats published by
  `value.ProfileStringFormats`. Compilation binds each format to its predicate
  and rejects unknown names. RFC 3339 time components need two digits.
  Leap seconds are checked at the end of the UTC day. Patterns follow the Go
  profile's classes and rune boundaries (`\s`, `.`,
  `\b`, `\B`), never match between surrogate halves, and `^`/`$` anchor the whole
  input.

Inferred client and handler types project kinds, openness, required members,
arrays and literals (numbers as `JSONNumber`); `Capability.descriptor` is the
admitted `CapabilityDescriptor`. Each capability and method exposes the frozen
`identityModel` used to compute its `identity`. Capability methods are sorted
by name and method descriptions are empty in this model. `CONFLICT_CODE`
identifies a refusal to reuse a command ID for a different request.
Runtime admission still checks every value.

## Cancellation and result evidence

`ProcessError.outcomeUnknown` reports whether a dispatched request lacks a
validated result. Its `code` belongs to the generated `ProcessErrorCode`
vocabulary and `cause` keeps the local failure.

| Observation | `code` | `outcomeUnknown` |
| --- | --- | --- |
| Cancelled before the write is attempted | `cancelled` | `false` |
| Local frame or capacity refusal, or remote refusal before the handler | rejection category | `false` |
| Cancelled while awaiting a dispatched request, or a remote cancelled reply | `cancelled` | `true` |
| Handler error, invalid reply, interrupted write or lost response | `outcome_unknown` | `true` |

A handler cannot forge a pre-dispatch refusal by throwing a framework code.
A handler that did not perform a call throws `Refusal` from `@frame/sdk` with
its own `code` and `message`; the caller receives the same `Refusal` instead of
a `ProcessError`. A refusal thrown after a failed stream delivery stays unknown.
Cancellation does not prove rollback or permit replay, and a valid returned
result is kept even if the handler saw cancellation. The peer encodes the
admitted capture and assigns a transport identity only after the frame fits; a
dispatched call keeps its capacity until its reply or shutdown. On channel loss
pending calls settle with the transport failure before unit lifetimes are
notified, and `serve` receives the terminal reason.

The close reply waits for accepted work and reports an unknown outcome when
release is unconfirmed or the Lifetime failed. `serve` returns the bounded close
failure with any transport failure. Invocation failures belong to their replies
and activation work failures to the close report.

Each streaming call owns its chunk deliveries. Consumer errors, invalid chunks,
overlapping emits and an early final result fail that call even if the producer
catches the emit rejection, and completion joins the accepted consumer. Imported
calls, including their chunk consumers, belong to the unit's Lifetime, so
shutdown joins them before cleanup. A call captures its signal, command identity
and stream callback once at admission.

## Query and command identity

The frozen method descriptor decides query or command. A command requires the
caller's original `commandID` in `RequestOptions`, forwarded unchanged to
`CallContext.commandID`; queries reject one. Identities are nonempty valid
Unicode within `frame.MaxCommandIDCharacters` code points. The SDK never
substitutes a transport sequence or deduplicates effects. TypeScript signatures
require the identity for commands and `onChunk` exactly for streaming methods.

Use `validCommandID(value)` when reading a retained command ID. It applies the
same Unicode and length rules as invocation admission and Go's `frame.ValidCommandID`.
It leaves the original string untouched.

For a record that needs both canonical JSON and its content digest, call
`identifyJSON(value)` once. The frozen result pairs `canonical` with the
lowercase SHA-256 `digest` of its UTF-8 bytes, matching Go's `value.JSON`.
Use `digestJSON(value)` when only the digest is needed. A digest identifies
content. The caller supplies the separate command identity.

## Calling-owner evidence

Use `admitCallerInvocation(value)` when reopening caller evidence. It validates
and freezes the same fields that the transport admits. The host decides which
origins and targets may exercise an operation.

`RequestOptions.invocation` sends the caller's `Invocation` (`id`, `origin`,
optional `parent` and `target`) with a call, and `CallContext.invocation` holds
the evidence a handler received. Each field must belong to the invocation or
its target when read. An inherited value cannot supply a missing field.
Pass the received value on to the calls a handler makes for the same work.
Malformed evidence is refused before dispatch.
Evidence grants no authority; the receiving business owner decides what it
permits.

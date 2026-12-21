# Local process protocol

[wire.json](../wire/wire.json) owns the limits, methods and stable error codes.
The Go message catalog owns field names, required members and nested types.
Node gets its TypeScript declarations and decoders from this catalog. The Go
wire profile's `messageSchema` digests the catalog's canonical JSON Schema.
Its `protocol` digests the canonical profile without that field. Peers compare
this identifier at hello and negotiate the smaller of the positive signed
64-bit offer and the local frame limit.

A frame is one UTF-8 JSON object followed by LF, within the negotiated bound
including LF. Each endpoint issues increasing canonical positive decimal string
IDs; commands, attempts and business operations keep their own identities.
Duplicate keys and malformed frames terminate the channel.

Requests are `{id,method,params}` with a nonempty string method and an object
payload. A malformed envelope closes the channel. An answer has the original ID and exactly one
of `result`, `error:{code,message}` or, for a call, `refusal:{code,message}`.
A refusal for any other method is a protocol error. The peer closes the
channel and pending operations retain unknown outcomes.
Cancellation is the notification `{method:"cancel",params:{id}}`. A stopped wait
never proves a mutation did not execute.

| Direction | Method | Request | Success |
| --- | --- | --- | --- |
| Host → child | hello | protocol, maxFrameBytes | protocol, unit, maxFrameBytes, imports and exports (name → contract digest) |
| Host → child | prepare | imports: slot → ordered array of {handle,source} | true |
| Host → child | activate | empty object | true |
| Either | call | handle, member, input; commands require commandID; streaming calls include a stream token; optional invocation evidence | final value |
| Either | chunk | stream, value | true once consumed |
| Host → child | close | empty object | true after a clean Lifetime close |

A source is the exact Frame ExportRef; Point grants also carry their registered
service in `valueContract`. Only the Host projects bindings: a missing optional
provider is an empty array and a unit without exports has an empty export object.
Handles are scoped to the execution and contract. The Host verifies the complete
import and export sets and digests.

## Lifecycle

Both SDKs follow the startup stages in `duplex.UnitStartup`. Repeating a
completed stage or skipping a stage returns `invalid_request`. A closing
unit refuses new work with `closed`. A capacity refusal leaves the current
stage available for a later request.

Preparation validates imports before the author callback. Activation may use the
imports; calls to exports are accepted only after activation completes. Neither
acknowledges success after its work is cancelled or the Lifetime starts closing,
and failures after author code runs keep dispatched outcome evidence. A
negotiated Host may request close even when activation never began; the reply
joins the Lifetime and reports `outcome_unknown` for unconfirmed cleanup or close
failure. The Runner independently proves process exit.

Senders wait for each chunk acknowledgement, readers keep processing during
nested calls and peers refuse excess frames and work rather than buffer without
bound.

## Outcomes

| Observation | Category | Evidence |
| --- | --- | --- |
| Local cancellation before the request enters the output queue | local cancellation cause | Not dispatched. |
| Framework refusal before the handler | `invalid_request`, `capacity`, `contract_mismatch` or `closed` | The handler was not entered. |
| Cancellation after dispatch, including a handler's cancelled reply | `cancelled` | Effect unknown. |
| Business refusal returned alone by the handler | `refusal` | The business owner did not perform the request. |
| Any other handler failure, panic, invalid result or lost response after dispatch | `outcome_unknown` | Effect unknown. |
| Validated success | result | The service returned it; settlement stays with the business owner. |

In Go a received `cancelled` matches both `context.Canceled` and
`frame.ErrOutcomeUnknown`, while local cancellation before dispatch matches only
its cause. A handler cannot forge a framework refusal by returning a framework
code, and neither cancellation nor an unknown outcome authorizes replay.

A refusal is the business owner's own definite answer, `frame.Refusal` in Go and
`Refusal` in TypeScript. It crosses the wire unchanged and the caller receives the
same value. Go handlers may wrap a single refusal with context. A refusal
joined with any other cause, including another refusal, leaves the outcome
unknown.

Each accepted request reserves an unknown reply before invoking its handler, so a
panic or goroutine exit still produces one reply with the original ID; a queue
failure ends the channel. The finalizer never calls the handler or arbitrary
error methods, and local panic causes never become remote error text. The sender
rechecks cancellation once it holds outbound admission: cancellation visible then
consumes no ID, slot or frame.

## Commands and streams

The declared method decides query or command. Queries omit `commandID`. Commands
carry the caller's nonempty valid Unicode
identity within `maxCommandIDCharacters`, unchanged across relays. Unary calls
omit `stream`; streaming calls carry a token within Frame's name rules.
When present, both fields must be strings. A malformed payload, including a
null identifier, returns `invalid_request`. A correctly typed identifier that
violates the method's requirements returns `contract_mismatch`. Both refusals
precede the handler.

A call may carry `invocation`, the caller's `call.Invocation` evidence. The
receiver refuses malformed evidence with `invalid_request` before the handler and
otherwise hands it over unchanged: Go attaches it to the handler's context, where
`call.InvocationFrom` reads it and every call made under that context relays it.
The Node client captures the supplied invocation fields once before reading
the input. Only the handler can refuse a request. A failure reading or
encoding the returned value leaves the outcome unknown.
Evidence grants no authority; the receiving business owner decides what it
permits.

Each stream endpoint keeps its first delivery failure for the whole call:
consumer rejection, invalid chunks, panic, goroutine exit, overlapping deliveries
or a final result overtaking an accepted delivery prevent success even if the
producer ignores the failed acknowledgement. Finishing a call joins accepted
deliveries, so an escaped emitter cannot publish afterwards.

# Process protocol

A Host and a unit in another process speak this protocol over one byte stream: the
standard streams of a child process or a TLS connection.
[wire.json](../wire/wire.json) defines the limits, methods and error codes, and
[shapes.go](../../../internal/duplex/shapes.go) the messages. The Node SDK is
generated from both.

## Frames

A frame is one JSON object in UTF-8 followed by LF. Its length, including the LF,
must not exceed the frame limit.

| Message | Form |
| --- | --- |
| Request | `{id, method, params}` |
| Cancellation | `{method: "cancel", params: {id}}` |
| Result | `{id, result}` |
| Failure | `{id, error: {code, message}}` |
| Refusal of a call | `{id, refusal: {code, message}}` |

Each side numbers its own requests with increasing decimal strings. Every request
gets one answer. A cancellation only asks the handler to stop, so the request
still gets its answer.

A side can have `maxInFlight` requests open. The other side answers any more with
`capacity`. A frame that is too long, has another form or repeats a key ends the
connection, and so does an answer without a request. Params that do not fit the
method get `invalid_request`.

## Methods

| Direction | Method | Params | Result |
| --- | --- | --- | --- |
| Host to unit | `hello` | `protocol`, `maxFrameBytes` | `protocol`, `maxFrameBytes`, `unit`, `imports`, `exports` |
| Host to unit | `prepare` | `imports`: for each slot an array of grants | `true` |
| Host to unit | `activate` | `{}` | `true` |
| Both | `call` | `handle`, `member`, `input`, and `commandID`, `stream`, `invocation` when they apply | the output |
| Both | `chunk` | `stream`, `value` | `true` when the receiver has consumed the value |
| Host to unit | `close` | `{}` | `true` after the unit has closed cleanly |

`protocol` is a digest of the messages and of wire.json. Each side refuses
another digest. The smaller `maxFrameBytes` becomes the frame limit. `imports` and
`exports` map names to contract digests, and the Host refuses a unit that differs
from its declaration.

A grant is `{handle, source}`. The grant of a portable Point member also has
`valueContract`, the contract of the service behind it. An optional import without
a provider is an empty array.

The unit accepts `hello`, `prepare` and `activate` once and in this order.
Another order gets `invalid_request`. A unit can call its imports as soon as
`activate` runs, and it accepts calls after `activate`. A failure in the author's
code during `prepare` or `activate` closes the unit. `close` is valid at any time.

## Calls

A command needs the caller's `commandID`, and a query must not have one. Relays
pass it on unchanged. A streaming call needs a `stream` token, and other calls
must not have one. Its producer sends each value as a `chunk` and waits for the
answer before it sends the next.

`invocation` describes the original caller. The receiver hands it to the handler,
and calls made while the handler runs carry it further. It grants no permission.

## Outcomes

| Answer | Meaning for the caller |
| --- | --- |
| Result | The handler returned this value, and it matches the contract. |
| `refusal` | The handler states that it did not perform the request. |
| `invalid_request`, `capacity`, `contract_mismatch`, `closed` | The handler never ran. |
| `cancelled`, `outcome_unknown` or no answer | The request may have taken effect. |

A handler cannot produce the codes of the third row. The message of such an answer
tells what is wrong with the request. A failure, a panic, an invalid result or a
chunk that was not consumed becomes `outcome_unknown`, even when the handler then
returns a result. That answer never contains the cause. The side that ran the
handler writes it to its own log.

Go represents a refusal as `frame.Refusal` and TypeScript as `Refusal`. A handler
may wrap one refusal, but a refusal joined with another error is an unknown
outcome. In Go, `cancelled` matches both `context.Canceled` and
`frame.ErrOutcomeUnknown`.

Do not repeat a command after an unknown outcome. Ask its owner first.

# Python local-process SDK

`tangerg-frame` is the distribution and `frame_sdk` the import. It implements
Frame's managed local-process conversation: unary and streaming queries and
commands in both directions over stdio on POSIX, with Python 3.12 or later.

Verify the wheel against `SHA256SUMS` and install it into the plugin's
environment. [v0.10.0 downloads](https://github.com/Tangerg/frame/releases/tag/v0.10.0)

```sh
python3 -m pip install ./tangerg_frame-0.10.0-py3-none-any.whl
```

Configure the Host with that environment's interpreter and the entry point.
[`examples/authoring/python/plugin.py`](../../examples/authoring/python/plugin.py)
is a complete document plugin whose command calls only its approved `documents`
store with the original command identity.

```python
import asyncio
from frame_sdk import Capability, Prepared, Unit, parse_json, serve_stdio

contract = Capability(parse_json(open("service.json", "rb").read(), descriptor=True))

def prepare(setup):
    def echo(value, context):
        context.check_cancelled()
        return value
    return Prepared({"echo": {"echo": echo}})

asyncio.run(serve_stdio(Unit("worker", {}, {"echo": contract}, prepare)))
```

The descriptor declares each method's name, kind, description and schemas.
Preparation captures the callback table once, before activation. Queries carry
no command identity; commands need a nonempty Unicode identity within the shared
bound, never a transport sequence number.

## Values and contracts

`parse_json` refuses duplicate members, nonfinite numbers, invalid Unicode and
documents beyond the shared limits. Numbers are immutable `JSONNumber` lexemes:
`JSONNumber("1.0")` and `JSONNumber("1e0")` compare equal in predicates but have
different descriptor digests. Python `int` is an exact integer; floats are
refused and `bool` never satisfies a numeric schema. Missing members and null
stay distinct.

Keywords, edges, budgets, formats and pattern atoms come from the generated Go
profile. `jsonschema` evaluates leaf assertions while a bounded traversal walks
the admitted graph, independent of Python's call-stack limit, with exact
arithmetic, local references, patterns and formats adapted to Frame semantics.
Equality assertions ignore object member order and preserve array order.
No external resource is fetched and same-instance reference cycles are refused.
The shared schema corpus runs here too.

## Work and outcomes

`prepare` receives immutable slots, each an ordered tuple of `Imported` values;
an empty tuple is approved absence. Imported calls are allowed from activation
on; exported handlers start after activation. `Prepared` can supply an activation
callback receiving `CallContext`.

- Handlers check `CallContext.cancelled` or await `wait_cancelled()`; pass the
  context to `Remote.invoke` to propagate cancellation. Before dispatch a caller
  gets `asyncio.CancelledError`; after dispatch `ProcessError.outcome_unknown` is
  true for `cancelled` and `outcome_unknown`, and the call keeps its capacity
  until the reply. Nothing is replayed, a valid result stays authoritative and
  handler exceptions cannot forge a pre-dispatch refusal.
- `setup.lifetime.spawn(coroutine)` owns background tasks and
  `setup.lifetime.cleanup(async_callback)` registers cleanup. Shutdown signals
  handlers, cancels and joins tasks, waits for call intervals and runs cleanup in
  reverse order. `begin_close()` retires early; a later `close` joins it and
  acknowledges only clean cleanup.
- Queue, frame and pending-call sizes use the wire limits. A transport or
  decoding failure leaves a dispatched call unknown with its cause. A `close`
  acknowledgement proves only protocol cleanup; the execution owner observes the
  child's exit and may terminate a plugin that ignores cancellation.
- `SystemExit` and `KeyboardInterrupt` reach the interpreter; ordinary
  exceptions leave the call unknown.

## Streaming

A method with a `stream` schema awaits `context.emit(chunk)`. A call to a
streaming import supplies `on_chunk(value, delivery_context)` to `Remote.invoke`
and may await each acknowledgement before the producer continues. Invalid,
failed or overlapping deliveries prevent a successful result, and a final result
joins a running consumer first. `serve_stdio` uses asyncio pipes; compatible byte
streams can use `serve` directly.

## Verification

`python scripts/check-python-sdk.py` builds the wheel, installs it into an
isolated environment, runs the protocol tests outside the checkout and runs the
real Go Host interoperability test, including a streaming query that calls back
into its Go store. `scripts/generate.go` owns the profile resources and version.

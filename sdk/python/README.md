# Python local-process SDK

`tangerg-frame` is the Python distribution; applications import `frame_sdk`.
The SDK implements Frame's managed local-process conversation for queries and
commands. The wheel requires Python 3.12 or later and supports unary and
streaming calls in both directions over local stdio on POSIX.

Download the wheel and `SHA256SUMS`, verify the wheel against its recorded
checksum and install it into the plugin's Python environment. [v0.9.0 downloads](https://github.com/Tangerg/frame/releases/tag/v0.9.0)

```sh
python3 -m pip install ./tangerg_frame-0.9.0-py3-none-any.whl
```

Configure the Host with that environment's Python executable and the plugin
entry point. `examples/authoring/python/plugin.py` is a complete
HTML document authoring plugin using the standard-library HTML parser and
Unicode character database. Its command normalizes a document and calls only
the store approved for its `documents` import, preserving the original command
identity. That store owns persistence and command reconciliation.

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

The descriptor must declare the exact method name, kind, description, input and
output schemas. `Capability` captures the descriptor. Preparation binds and
captures the callback table exactly once, before activation.
Queries omit command identity entirely. Commands require a nonempty Unicode
identity within the shared portable bound. Transport request sequence numbers
never become business command identities.

## Values and contracts

`parse_json` rejects duplicate members, nonfinite numbers, invalid Unicode and
documents beyond the shared depth, number or descriptor limits. Numeric
lexemes are represented by immutable `JSONNumber` values. `JSONNumber("1.0")`
and `JSONNumber("1e0")` compare mathematically in schema predicates but retain
different descriptor digests. Python `int` can be supplied as an exact integer;
use `JSONNumber` for decimal and exponent values. Implicit float conversion is
rejected. Python `bool` never satisfies an integer or number schema. Missing
members and JSON null remain distinct.

Schema keywords, graph edges, budgets, formats and pattern atoms come from the
generated Go portable profile. The mature `jsonschema` engine evaluates leaf
assertions; a bounded traversal adapter evaluates the admitted schema graph
without relying on Python's smaller call-stack limit. The SDK adapts exact
arithmetic, equality, local references, patterns and formats to Frame's admitted semantics. No external schema resource
is fetched. References may consume instance depth; same-instance cycles are
refused. The shared Go/Node schema corpus also verifies Python, including its
numeric spellings, local-reference graph and Unicode boundary behavior.

## Work and outcomes

`prepare` receives immutable exact import slots, each an ordered tuple of
`Imported` values. An empty tuple is approved absence. It performs no provider
search. Calls on an imported `Remote` are permitted during activation and active
service; exported handlers begin only after activation completes. `Prepared`
can supply an activation callback receiving `CallContext`.

An asynchronous handler may check `CallContext.cancelled` or await
`CallContext.wait_cancelled()`.
Pass the same context to `Remote.invoke` to propagate cancellation through nested
calls. A caller canceled before dispatch receives `asyncio.CancelledError`.
After dispatch, `ProcessError.outcome_unknown` is true for `cancelled` and
`outcome_unknown`. Canceled outbound calls keep their original capacity slot
until the original reply or disconnection. No operation is replayed automatically.
A valid returned result remains authoritative even if cancellation arrives later.
Handler exceptions and invalid outputs cannot forge a pre-dispatch refusal.

Use `setup.lifetime.spawn(coroutine)` for owned background tasks and
`setup.lifetime.cleanup(async_callback)` for resource cleanup. Shutdown signals
accepted handlers, cancels and joins owned background tasks, waits for each
original call interval to finish and runs cleanup in reverse registration order.
A handler can start retirement with `setup.lifetime.begin_close()` and return.
The lifetime runs cleanup as soon as its work exits. A later protocol `close`
joins that retirement and acknowledges it only if cleanup succeeded.
The serving coroutine also joins the reader and writer. Cancellation does not
prove a handler stopped. A plugin that ignores cooperative cancellation can
delay shutdown; the independent process execution owner decides when to terminate
it and waits for its actual exit.

The output queue, frame size and pending calls use the original wire limits.
If a transport or decoding failure interrupts a dispatched call, its
`ProcessError` reports an unknown outcome and retains the original failure as
its exception cause. Protocol messages use binary stdin/stdout. Write diagnostics
to stderr. A `close` acknowledgment proves local protocol cleanup only. The
Host's original runner or execution owner must still observe the original child's exit.

`SystemExit` and `KeyboardInterrupt` raised by a handler or stream consumer
reach the interpreter. Ordinary exceptions leave the dispatched call with an
unknown outcome. The runner observes process exit through the original child.

## Streaming

A method with a `stream` schema emits each chunk by awaiting
`context.emit(chunk)`. A call to an approved streaming import supplies
`on_chunk(value, delivery_context)` to `Remote.invoke`. The caller may await
the original chunk acknowledgement before allowing the producer to continue.
An invalid, failed or overlapping delivery prevents a successful final result.
If a final result arrives while the consumer is still running, the stream joins
that consumer before returning the failed conclusion. Each call keeps its own
cancellation and at most one accepted chunk delivery.

`serve_stdio` uses asyncio pipes on POSIX. Applications with compatible byte
streams can use `serve` directly.

## Verification

From the repository root run `python scripts/check-python-sdk.py`. It builds a
wheel, installs it into an isolated virtual environment, copies the example and
shared corpus outside the checkout, runs Python protocol tests and invokes the
real Go Host interoperability test with that installed executable, including a
streaming document query that calls back to its approved Go store. Generated
profile resources and the package version are owned by `scripts/generate.go`.
The pipe test does not replace the separate durable runner integration gate.

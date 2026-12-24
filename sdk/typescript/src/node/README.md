# Node process units

`@frame/sdk/node` runs a unit as a Node process. The Host starts the process and
talks to it through its standard input and output. Write diagnostics to standard
error, because standard output belongs to the [protocol](../../../go/process/WIRE.md).

## Write a unit

```js
import { Capability, serve } from "@frame/sdk/node";
import contracts from "./contracts.json" with { type: "json" };

const files = new Capability(contracts.files.descriptor);
const counter = new Capability(contracts.counter.descriptor);

await serve({
  id: "word-counter",
  imports: { files },
  exports: { counter },
  setup({ imports }) {
    return {
      counter: {
        async count({ path }, { signal }) {
          const { text } = await imports.files.read({ path }, { signal });
          return { words: text.split(/\s+/).filter(Boolean).length };
        },
      },
    };
  },
});
```

A `Capability` is a portable service contract, made from the descriptor that its
owner publishes. In TypeScript a literal descriptor also gives the handlers and
clients their types. Every input and output is checked against its schema.

| Import | `setup` receives |
| --- | --- |
| `files` | A client. |
| `optional(files)` | A client, or `undefined` if there is no provider. |
| `collection(files)` | A list of `{ source, client }`, one for each member of the point. |

## Start and stop

1. `setup` acquires resources and returns a handler table for every export. It
   cannot call its imports yet.
2. The callback of `onActivate` runs when the Host activates the unit. It can call
   imports, and `work.start` starts background work. If that work fails, the unit
   closes and `serve` rejects.
3. Handlers receive calls.
4. When the Host closes the unit or the input ends, the `lifetime` of the unit
   closes. It aborts its signal, waits for calls and work, and releases what the
   unit acquired. `serve` then returns, or rejects if something failed.

[Lifetimes](../../README.md#release-what-you-acquire) work as in the browser.

## Calls

A handler receives the input and a context. A client method takes the input and
options with matching names:

| Context | Client option | Meaning |
| --- | --- | --- |
| `signal` | `signal` | Cancels the call. |
| `commandID` | `commandID` | Identifies a command. A query has none. |
| `emit(chunk)` | `onChunk(chunk)` | Sends or receives a chunk of a streaming method. Await each `emit`. |
| `invocation` | `invocation` | Tells for whom the work is done. |

Choose one `commandID` for each business operation, and use it again when you
repeat that operation. The SDK does not detect repeated commands. That is the task
of the service that performs them.

Pass the `invocation` on when a handler calls another service for the same work. It
is evidence and grants nothing.

## Failures

A handler that has not performed the request throws `Refusal` from `@frame/sdk`.
The caller receives the same code and message. Every other failure is a
`ProcessError`:

| `outcomeUnknown` | Meaning |
| --- | --- |
| `false` | The handler did not run. |
| `true` | The handler may have run. It failed, its result was invalid, the call was cancelled or the connection was lost. Ask the owner of the operation before you repeat a command. |

`code` tells the reason, for example `cancelled` or `capacity`.

The caller never gets the error of your code. `serve` writes it with `console.error`,
or passes it to the `log` function of its options. This also applies to a `setup` or
`onActivate` that fails.

## Check and identify data

`compileSchema(schema)` returns a function that checks a value and returns a copy.
If the value does not fit, it throws a `SchemaMismatch` that names the wrong place. A
schema can use the [keywords that Frame supports](../../../go/value/README.md).
Large numbers stay exact; `projectNumbers` from `@frame/sdk/json` turns the copy
into plain numbers.

`identifyJSON(value)` returns the canonical text of a value and its digest, which
are the same as those of `value.JSON` in Go. `digestJSON` returns only the digest.
To check an ID or an invocation that you have stored, call `validCommandID` or
`admitCallerInvocation`.

# Frame TypeScript SDK

`@frame/sdk` is for the author of a plugin module: contracts, units, lifetimes and
exact JSON. An application whose pages run units also needs `@frame/runtime`.

Download `frame-sdk-<version>.tgz` from a
[release](https://github.com/Tangerg/frame/releases/latest):

```sh
npm install ./frame-sdk-<version>.tgz
```

| Import | Contents |
| --- | --- |
| `@frame/sdk` | Contracts and units for browser modules, and lifetimes. |
| `@frame/sdk/node` | Units that run as a Node process. [Guide](src/node/README.md) |
| `@frame/sdk/react` | The lifetime of a mounted component. [Guide](src/react/README.md) |
| `@frame/sdk/json` | JSON with exact numbers. |
| `@frame/sdk/browser` | `readResponseBytes`, which reads a response up to a limit. |
| `@frame/sdk/lifetime` | The lifetimes alone. |

Only `@frame/sdk/node` needs the optional dependencies of the package. Only
`@frame/sdk/react` needs React 19 and, for TypeScript, its type package.

## Write a browser unit

```ts
import { defineUnit, Service } from "@frame/sdk";

const files = new Service<{ read(): string }>(filesContract);
const preview = new Service<{ text(): string }>(previewContract);

export default defineUnit({
  id: "preview",
  imports: { files },
  exports: { preview },
  setup({ imports }) {
    return { preview: { text: () => imports.files.read() } };
  },
});
```

- `Service`, `Point` and `Event` give a TypeScript type to a published
  `ContractRef`. The Host compares only the reference. Two contracts with the same
  type and different references do not fit together.
- `optional(files)` declares an import that can be missing. It is then `undefined`.
- An export of a point is one `contribution(metadata, value)`.
- `setup` receives the `imports`, the `configuration` and the `lifetime` of its unit.
  The Host has chosen the provider of each import.

## Release what you acquire

What you acquire or start in a lifetime ends with it:

```ts
const connection = await lifetime.acquire(
  "connection",
  (signal) => connect(url, signal),
  (connection) => connection.close(),
);
await connection.with((connection, signal) => connection.send(message, signal));
```

| Method | Use |
| --- | --- |
| `acquire` | A resource. If the lifetime closes while the resource is created, the resource is released when it arrives. |
| `withResource` | A resource for one piece of work. |
| `cleanup` | A cleanup without a value. Cleanups run in reverse order. |
| `run` | Work of the lifetime itself. Its failure becomes part of the close outcome. |
| `withWork` | Work for a caller, which handles the failure. |
| `branch` | A part that can close earlier than the rest. |
| `dependsOn` | Another lifetime that must not finish closing before this one. |

`close()` aborts the signal and waits for all work. Then it closes the acquired
resources and the branches, all at the same time, and at last it runs the cleanups.
If one resource needs another, acquire each in its own `branch` and let the first
branch `dependsOn` the second.

`close()` does not throw when something fails, but returns an outcome.
`closeFailure(outcome)` turns that into an error that names each failure, or into
`undefined`.

If a cleanup fails, the outcome is `unconfirmed`, and the providers of this lifetime
stay open. The code that knows when the resource is gone then calls
`confirmReleased` on its `Cleanup`, and the close goes on. Another `close()` returns
the new outcome, and `wait()` waits until everything is released. The signal of
`close` and `wait` ends only the waiting.

A lifetime accepts 4096 running tasks and 4096 resources, unless its constructor
receives other limits. Cleanups, acquired resources and branches all count as
resources.

## Exact JSON

A JavaScript number cannot hold every JSON number. `parseJSON` returns a `number`
where that is exact and otherwise a `bigint` or an `ExactNumber`, and
`stringifyJSON` writes all of them exactly. `JSON.stringify` cannot do that.

| Function | Use |
| --- | --- |
| `projectNumber`, `projectNumbers` | Get plain numbers. They fail if a number would change. |
| `compareJSONNumbers`, `isJSONInteger` | Work with exact numbers. |
| `equalJSON` | Compare values. The order of members and the spelling of numbers do not matter. |
| `canonicalJSON` | Get the text to hash. The spelling of numbers matters. |
| `cloneJSON`, `freezeJSON` | Copy a value. |
| `prettyJSON`, `formatJSONText` | Format a value or a text. |

The functions that write, compare or copy a value accept plain objects, arrays and
dates. They leave out members that are `undefined`, turn missing array items into
`null` and ignore `toJSON` methods.

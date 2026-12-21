# Frame TypeScript SDK

`@frame/sdk` contains typed native contracts, unit declarations, structured
resource ownership and exact JSON. The native entry point has no React or Node
runtime dependency. The published `package.json` owns the supported Node range in
`engines.node`; CI runs the installed tarball's entry checks on its minimum.
The Go SDK defines contract references, enum values, digest and name constraints,
default work and resource limits, and the close failure budget. TypeScript
projects these definitions and supplies typed callbacks, declarations and
lifetime operations. Browser hosts install `@frame/runtime` separately.

## Installation and entry points

Download `frame-sdk-<version>.tgz` from a
[release](https://github.com/Tangerg/frame/releases/latest) and run
`npm install ./frame-sdk-<version>.tgz`.

| Import | Use |
| --- | --- |
| `@frame/sdk` | Declare native contracts and units, acquire resources and manage lifetimes. |
| `@frame/sdk/browser` | Read a response stream up to an explicit byte limit with `readResponseBytes`. |
| `@frame/sdk/node` | Serve a portable unit over stdio; `identifyJSON`, `digestJSON`, `compareTokens` and `exactFields` support contract extensions. [Node guide](src/node/README.md) |
| `@frame/sdk/react` | Read the current mount lifetime with `useLifetime`. [React guide](src/react/README.md) |
| `@frame/sdk/json` | Parse, clone and serialize exact JSON values. |
| `@frame/sdk/lifetime` | Use lifetime and release primitives directly. |

The native and browser entries work with `--omit=optional`. The Node entry uses
the optional validation dependencies. The React hook needs React 19 and
`@types/react` for TypeScript.

Import `ContractRef`, `ContractKind`, `ContractMode`, `Digest` and `ReleaseState`
from `@frame/sdk`. Hosts import control messages from `@frame/runtime/protocol`,
Realm sessions from `@frame/runtime/browser` and mounting from `@frame/runtime/react`.

## Native contracts and units

A consumer owns each contract's name, version, digest, kind and execution mode
and constructs a `Service<T>`, `Point<Metadata, Value>` or `Event<Payload>` from
that published identity; equal TypeScript types never make identities
interchangeable. Constructors capture their fields before validation, so later
changes to caller objects cannot relabel an admitted identity or slot.

```ts
import { defineUnit, Service } from "@frame/sdk";

const files = new Service<{ read(): string }>(publishedFilesContract);
const preview = new Service<{ text(): string }>(publishedPreviewContract);

export default defineUnit({
  id: "preview",
  imports: { source: files, comparison: files },
  exports: { preview },
  setup({ imports }) {
    return {
      preview: {
        text: () => `${imports.source.read()} / ${imports.comparison.read()}`,
      },
    };
  },
});
```

A bare service is a required import and `optional(service)` an optional one;
each import exposes its `contract` and `optional`. `UnitDefinition` types an
author's input. The Host approves each slot independently and setup cannot select
another provider. A static Point export returns one contribution, such as
`{ preview: contribution({ format: "html" }, renderer) }`, admitted with the whole
ready batch; dynamic contributions use explicit publication and withdrawal.

## Ownership

The default task and resource capacities follow Go's lifetime limits. The
TypeScript child limit applies separately to direct branches. Provide
`{ tasks, resources, children }` to set explicit capacities.

- `Lifetime.run` starts owned work whose failures belong in the close report;
  `withWork` joins a caller's operation and returns its failure to that caller.
  Both register before invoking.
- `branch` creates an owned child, `cleanup` registers LIFO release before
  acquisition starts and `dependsOn` records an approved resource dependency.
  Closing cancels children, joins work, then releases dependents before
  providers.
- `close()` observes the initial settlement and `wait()` terminal release;
  cancelling either wait never cancels the exit, and concurrent callers share one
  exit identity. Reports hold bounded categories, not thrown payloads. Exit
  observers' failures are isolated from release evidence.

A cleanup exception leaves release unconfirmed until the adapter calls
`Cleanup.confirmReleased(evidence)`. Keep this handle with the adapter.
The lifetime discards the cleanup callback after its single attempt and
keeps providers until it receives proof. A release with a diagnostic reports
`{ status: "released", error }`. A retained unsubscribe function detaches
from its observer on cancellation or terminal publication.

`await owner.acquire("file", openFile, file => file.close())` reserves cleanup
before calling the creator and releases a late result if the owner is closing.
The creator owns rollback when it fails. A terminal handle retains only its exit
observation. `withResource(label, create, release, work)` returns only after
clean release: diagnostics reject with `FrameError` `close_failed`, unconfirmed
release with `close_unconfirmed`, each caused by the bounded `CloseOutcome`. A
work failure plus close failure is an `AggregateError` of both.

## Dynamic Node contracts

`new Capability(value)` checks a decoded descriptor or JSON text. A literal
descriptor keeps its inferred method types. An external `unknown` value yields
a dynamic client after validation. If your protocol wraps a service descriptor,
`captureDescriptor(value)` returns a deeply frozen copy under the descriptor
limits. A capability compiles identical schemas once from that snapshot.
An empty method target has the same identity as an omitted target.
`CapabilityDescriptor`, `MethodDescriptor` and `MethodKind` follow the Go SDK.
Use `MethodKindValues` to enumerate the published kinds.

Setup preserves mixed import cardinalities even when names are dynamic.
`isProviderCollection(binding)` narrows a bound slot to its readonly provider
list. Each provider's frozen `source` is an `ExportRef` including the
approved export's contract. A single service supplies a client, and an
absent optional service supplies `undefined`.

## Standalone schema admission

Use `compileSchema(schema)` from `@frame/sdk/node` for data that has a
portable schema without a service method. Compilation captures the schema
under the descriptor budget. Calling the returned function checks and
returns an independent `JSONValue`. Pass it directly to `projectNumbers` for a
consumer that needs ordinary numbers and must refuse precision loss.
`projectNumbers` also accepts unknown input, checking that it is a JSON value
and rejecting sparse arrays, non-record objects and cycles.
`SchemaMismatch` identifies a mismatch.
Invalid descriptors and data outside the JSON profile remain separate errors.
A method also enforces its own invocation rules, including non-null inputs.

## Exact JSON

`@frame/sdk/json` handles integers and decimals beyond JavaScript's exact
`number` range: `parseJSON`, `stringifyJSON`, `cloneJSON`, `freezeJSON`,
`equalJSON`, `prettyJSON`, `formatJSONText`, `ExactNumber` and numeric helpers.
Captures return `JSONValue` or `FrozenJSONValue`. `isJSONObject` checks the
container without traversing its fields or confusing an `ExactNumber` with
a record. Use plain records with
`Object.prototype` or a null prototype, including for HTTP query inputs.
Each record contributes its own enumerable fields before traversal enters
its children. Arrays use their original length and own indexes.
Holes and undefined items become null. Dates use the
stored instant in ISO format, with null for an invalid date. Custom `toJSON`
methods are ignored. Omitted members disappear and a small bigint may become
a number. `equalJSON` and schema assertions compare numbers mathematically,
ignore object member order and preserve array order. `formatJSONText`
changes only whitespace and is not validation. Protocol identities, epochs and
revisions are opaque strings.

Run `npm run check` from the repository root. Regenerate SDK types and
decoders from their Go declarations with `go generate ./...`.

# Architecture

Frame connects the plugins of an application. A plugin declares what it needs and
what it offers. The application decides who may use what. The Host applies these
decisions and keeps everything alive that is in use.

## Terms

| Term | Meaning |
| --- | --- |
| Contract | A published service, point or event. A service can be called, a point collects members from many plugins, and an event carries a payload. The digest of a contract identifies it. |
| Native, portable | A native contract is a Go or TypeScript type and works inside one Realm. A portable contract consists of JSON schemas and works everywhere. |
| Realm | A space whose units can share objects: the Host process or one page. |
| Unit | A part of a plugin that starts on its own. It imports and exports contracts. |
| Installation | A release of a plugin in a Host, with its configuration. |
| Driver | Runs the units of one profile, such as local processes. |
| Instance | A running unit. |
| Plan | The exact providers for what a caller wants to use. |
| Scope | The permission under which work is done. Fencing a scope ends that work. |
| Use | The right to use the providers of a plan. It keeps them alive. |

## From installation to release

1. `Install` records the release, its configuration and whether it is enabled.
2. `Plan` selects the providers of every import. If the choice is missing or not
   clear, it fails.
3. `Acquire` starts what is not running yet, checks the scope and returns a Use.
4. The caller borrows an implementation from the Use and calls it.
5. When the last Use has closed, instances can end: first the consumers, then their
   providers.

A step fails with `ErrStaleBinding` if the choice is no longer valid. The
[Host](../runtime/host/README.md) guide describes every step.

## Who decides

| Fact | Owner |
| --- | --- |
| What a service can do | Its published contract |
| What is installed and enabled | The Host, with a [store](../runtime/sqlite/README.md) also across restarts |
| Who may use which provider | The application |
| Whether an execution has ended | What runs it: the runner, the page or the session |
| Whether an operation was performed | The service that performs it |
| Whether a resource is released | The lifetime that owns it |

Nothing else can settle such a fact. A timeout, a lost connection or a cancelled
wait only means that nobody is watching any more.

## Where units run

| Driver | A unit runs | Its end is proven by |
| --- | --- | --- |
| Native Go | In the Host process | Its lifetime |
| [Managed process](../runtime/managed/README.md) | As a child process | The runner that started it |
| [Remote](../runtime/remote/README.md) | On a server that already runs, over mutual TLS | The end of its session |
| [MCP](../runtime/mcp/README.md) | On an MCP server | The end of its session, and the runner for a local server |
| [Browser](../runtime/browser/README.md) | In a page | The page, or the application that has destroyed it |
| [WebAssembly](../runtime/wasm/README.md) | In a sandbox in the Host process | The end of the guest |

Native units, local processes and units in a page are trusted. Frame does not
isolate them from the application.

## Results of a call

- A `frame.Refusal` means that the request was not performed.
- Any other failure after a request was sent is a `frame.ErrOutcomeUnknown`: the
  request may have been performed. This includes a cancelled call, a lost connection,
  an invalid result and a handler that failed.
- The error of a failed handler does not leave its process or page. The side that ran
  the handler writes it to its log.
- Frame never repeats a call. A caller gives every command an ID. Before you repeat
  a command, ask the service whether it has performed it, and use the same ID.

## Lifetimes

A `frame.Lifetime` owns the work and the resources of a unit, a Use or an
execution. Closing it cancels its context, waits for its work and then releases its
resources.

| To | Call |
| --- | --- |
| Close without waiting | `BeginClose`, which returns a `Close` |
| Wait until no cleanup is running | `Close.Wait`, or `Lifetime.Close` |
| Wait until everything is released | `Close.WaitReleased` |
| Confirm a release later | `ResourceHandle.ConfirmReleased` |
| Keep the original errors | `ObserveCloseCauses`, before the lifetime closes |

- `frame.ErrUnconfirmedRelease` means that a resource may still exist, because its
  cleanup failed or did not return. What it depends on stays open until the code
  that can see the real end confirms the release.
- `frame.ErrCloseFailed` means that a cleanup reported an error.
- A cancelled wait does not stop the closing. Wait again to get the result.

The [TypeScript SDK](../sdk/typescript/README.md#release-what-you-acquire) has the
same lifetimes. It runs cleanups in reverse order. Go orders them only by the
dependencies that you name.

## Go packages

A plugin imports packages from `sdk/go`. An application adds packages from
`runtime`.

| Package | Purpose |
| --- | --- |
| `sdk/go` | Contracts, plugins, services and lifetimes. Its name is `frame`. |
| [`sdk/go/value`](../sdk/go/value/README.md) | JSON values, numbers, schemas and digests |
| `sdk/go/call` | Tells a service for whom a call is made |
| `sdk/go/process`, `sdk/go/remote` | Serve a unit over standard streams or TLS |
| [`sdk/go/contractgen`](../sdk/go/contractgen/README.md) | Generates types from contracts and compares contracts |
| [`runtime/host`](../runtime/host/README.md) | Installs and connects plugins |
| [`runtime/distribution`](../runtime/distribution/README.md) | Builds, verifies and stores releases |
| [`runtime/sqlite`](../runtime/sqlite/README.md) | Keeps installations and executions across restarts |
| `runtime/transport` | Connects a new driver to units that speak the process protocol |
| `runtime/retirement` | Reports what keeps an installation in use |

The other packages in `runtime` are the drivers in the table above. For TypeScript,
see the [SDK](../sdk/typescript/README.md) and the
[runtime](../runtime/typescript/README.md).

## Upgrades

Frame is at version 0. Every release can change contracts, protocols and the
database, and its notes tell what to change.

1. Stop new work. Let all executions end and settle in the old Host.
2. Install the Host, the runner, the SDKs and the npm packages of the same release.
   Processes and pages of another protocol version cannot connect.
3. Generate your contract types again.
4. If the database schema has changed, the store refuses the old file. Start with a
   new one.

# Frame · 帧

Frame is a general-purpose plugin framework for hosts that need exact service bindings and predictable resource lifetimes. A plugin declares its imports and exports. Its host chooses providers and grants access. Frame freezes those choices and protects each implementation while it is in use.

## Try this checkout

Use the Go toolchain specified in [go.mod](go.mod). For Node workspaces use Node 24 or newer and npm. The native build/check example needs only Go.

```sh
printf '  TODO example  \n' | go run ./cmd/buildcheck -apply
```

It composes compiler passes, analyzers, a formatter and decorators under one snapshot. The host decides their order. To run a real zero-export Node plugin with two host-owned imports, use Linux or macOS:

```sh
npm ci
npm run build
go run ./examples/document-indexer
```

The indexer receives a document-scoped reader and writer, starts only after activation and stops through its original instance. The example uses a real child process, local runner, SQLite evidence and a temporary working directory.

## Where to start

These guides describe the source in this checkout.

| Role | Code | Contract |
| --- | --- | --- |
| Native plugin author | [Typed importer and exports](examples/authoring/native/plugins.go) | Declare slots once, obtain the approved values during setup, bind each implementation once. |
| Host author | [Build/check engine](examples/buildcheck/engine.go) | Select from a common snapshot, capture the choices, borrow members within one protected access. |
| Process author | [Node unit](examples/document-indexer/index.mjs) and [Go host](examples/document-indexer/main.go) | Local duplex stdio supports exact session handles, cancellation and backpressured streaming. |
| Python author | [Python SDK](python/frame/README.md) · [Document analysis plugin](examples/authoring/python/README.md) | Use exact JSON, approved query and command slots and acknowledged streaming through the original session. |
| Local plugin development | [Development workflow](examples/authoring/development/README.md) | Build an isolated browser candidate, commit through the original Host record and join the retired Realm. |
| Remote service integrator | [Authenticated connection](remote/README.md) | Configure exact targets with separate mTLS credentials and retain the original peer for each admitted session. |
| MCP host integrator | [Tools, text resources and prompts](process/mcp/README.md) | Bind approved operations through managed stdio or a configured HTTPS session. |
| Browser and React author | [Browser exercise](examples/authoring/browser) · [React adapter](sdk/src/react/README.md) | Native objects remain in their original realm and are held for the duration of their use. |
| Wasm author | [Transforms and WASI commands](wasm/README.md) | Expose one portable query through a bounded, isolated WebAssembly guest. |
| Distribution or operations | [Archive tools](cmd/frame/README.md) · [Archive format](distribution/README.md) · [Runner](process/runner/README.md) · [SQLite](sqlite/README.md) | Content identity, installation authority, real process exit and business settlement have separate owners. |

For a rejected declaration plan, [Host import diagnostics](host/README.md)
retain the original consumer, slot and providers for Go, JSON and human output.
Archive inspection remains separate: `frame inspect plugin.zip --format text`
explains the verified content and the binding and execution decisions that still
require an application Host. Omit `--format` for the machine-readable JSON report.

Create the native author example as an independent project from this checkout:

```sh
go run ./cmd/frame new --out ../document-plugin --module example.org/document-plugin
cd ../document-plugin
go mod tidy
go test -race ./...
```

`--version` selects a published or locally distributed Frame candidate. The
default is projected from the SDK release manifest. The generated project runs
the original author's actual conversion, resource cleanup and failed-setup
recovery tests through the public module.

## Install v0.7.0

v0.7.0 adds bounded WebAssembly transforms and WASI commands, duplex streaming
for Python plugins, standalone process hot reload and managed Go execution on
Windows. MCP hosts can bind approved tools, text resources and prompts over
stdio or Streamable HTTPS. The upgrade guide covers changes to Go host and
driver interfaces and MCP tool declarations. [Upgrade from v0.6.0](https://github.com/Tangerg/frame/blob/v0.7.0/docs/releases/v0.7.0.md)

Install the Go module in an application:

```sh
go get github.com/Tangerg/frame@v0.7.0
```

Install the command-line tools when needed:

```sh
go install github.com/Tangerg/frame/cmd/frame@v0.7.0
go install github.com/Tangerg/frame/cmd/frame-runner@v0.7.0
```

Download the SDK archives and `SHA256SUMS`. Verify the archives against those
checksums before installing them in your project. [v0.7.0 downloads](https://github.com/Tangerg/frame/releases/tag/v0.7.0)

```sh
npm install ./frame-sdk-0.7.0.tgz
python3 -m pip install ./tangerg_frame-0.7.0-py3-none-any.whl
```

The tarball includes native, Node, browser and React entries. The wheel requires
Python 3.12 or later and supports unary and streaming calls in both directions
over local stdio on POSIX. [TypeScript SDK guide](https://github.com/Tangerg/frame/blob/v0.7.0/sdk/README.md) · [Python SDK guide](https://github.com/Tangerg/frame/blob/v0.7.0/python/frame/README.md) · [Changelog](https://github.com/Tangerg/frame/blob/v0.7.0/CHANGELOG.md)

## Repository

| Responsibility | Physical owner |
| --- | --- |
| Callable contract semantics and structured resource lifetimes | Root Go package `frame` |
| Plugin installation, contracts, selection, exact binding and admission | `host/` |
| JSON/schema admission, Go codec models and SHA-256 identities | `value/` |
| Pure calling-owner identity, provenance, concrete targets and refusal values | `call/`; contains no execution, authorization or receipt ownership |
| Published contract projections for Go and TypeScript | `contractgen/` |
| Managed local execution | `process/` for admission of an attached session, `process/runner/` for child ownership, `process/mcp/` for optional MCP interoperability |
| Browser execution and its control messages | `browser/` for the Go bridge and DTOs, `sdk/src/browser/` for the browser runtime |
| Artifact distribution and durable evidence | `distribution/` and `sqlite/` |
| TypeScript consumption | `sdk/`, published as `@frame/sdk` with subpath imports |
| Python consumption | `python/frame/`, packaged as `tangerg-frame` with the `frame_sdk` import; semantic profiles are generated from their Go owners |
| Authenticated remote sessions | `remote/` owns TLS credentials and authentication; `process.Connect` owns the transferred channel and wire conversation |
| Executables | `cmd/frame` for projects, archives and contracts; `cmd/frame-runner` for direct child supervision; `cmd/framedev` for the local development loop; `cmd/authorhost`, `cmd/buildcheck`, `cmd/document` for the examples |

[Architecture and migration](docs/architecture.md) · [Authoring adoption and verification](docs/authoring-adoption.md) · [Original design proposal (PDF)](docs/Frame-Framework-Proposal-ZH.pdf) · [Original proposal source](docs/Frame-Framework-Proposal-ZH.md) · [Development and verification](DEVELOPMENT.md) · [Code rules](AGENTS.md)

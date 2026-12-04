# Frame · 帧

Frame is a general-purpose plugin framework for hosts that need exact service bindings and predictable resource lifetimes. A plugin declares its imports and exports. Its host chooses providers and grants access. Frame freezes those choices and protects each implementation while it is in use.

## Try this checkout

Use the Go toolchain specified in [go.mod](go.mod). For Node workspaces use npm and the Node version that [the SDK manifest](sdk/typescript/package.json) declares in `engines.node`. The native build/check example needs only Go.

```sh
printf '  TODO example  \n' | go run ./examples/cmd/buildcheck -apply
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
| Python author | [Python SDK](sdk/python/README.md) · [Document analysis plugin](examples/authoring/python/README.md) | Use exact JSON, approved query and command slots and acknowledged streaming through the original session. |
| Local plugin development | [Development workflow](examples/authoring/development/README.md) | Build an isolated browser candidate, commit through the original Host record and join the retired Realm. |
| Remote service integrator | [Authenticated connection](sdk/go/remote/README.md) | Configure exact targets with separate mTLS credentials and retain the original peer for each admitted session. |
| MCP host integrator | [Tools, text resources and prompts](sdk/go/mcp/README.md) | Bind approved operations through managed stdio or a configured HTTPS session. |
| Browser and React author | [Browser exercise](examples/authoring/browser) · [React adapter](sdk/typescript/src/react/README.md) | Native objects remain in their original realm and are held for the duration of their use. |
| Wasm author | [Transforms and WASI commands](sdk/go/wasm/README.md) | Expose one portable query through a bounded, isolated WebAssembly guest. |
| Distribution or operations | [Archive tools](cmd/frame/README.md) · [Archive format](sdk/go/distribution/README.md) · [Runner](internal/runner/README.md) · [SQLite](sdk/go/sqlite/README.md) | Content identity, installation authority, real process exit and business settlement have separate owners. |

For a rejected declaration plan, [Host import diagnostics](sdk/go/host/README.md)
retain the original consumer, slot and providers for Go, JSON and human output.
Archive inspection remains separate: `frame inspect plugin.zip --format text`
explains the verified content and the binding and execution decisions that still
require an application Host. Omit `--format` for the machine-readable JSON report.

Create and run a standalone native word-count plugin against this checkout.

```sh
frame_checkout="$(pwd)"
go run ./cmd/frame new --out ../word-count --module example.org/word-count
cd ../word-count
go mod edit -replace "github.com/Tangerg/frame=$frame_checkout"
go mod tidy
go test -race ./...
```

The generated test installs the plugin in a Host and calls its typed service
through the public Go SDK. The local replacement selects the source in this
checkout. The released `frame new` pins its own SDK version, so a project
created with the installed CLI can use the generated module directly.
The [native document example](examples/authoring/native/README.md) covers
conversion, resource cleanup and failed setup.

## Install v0.9.0

Add the Go SDK to an application.

```sh
go get github.com/Tangerg/frame/sdk/go@v0.9.0
```

Install the command-line tools you use.

```sh
go install github.com/Tangerg/frame/cmd/frame@v0.9.0
go install github.com/Tangerg/frame/cmd/frame-runner@v0.9.0
go install github.com/Tangerg/frame/cmd/framedev@v0.9.0
```

Download the SDK archives and `SHA256SUMS` from the release. Verify the archives
against those checksums before installing them in your project. [v0.9.0 release notes and downloads](https://github.com/Tangerg/frame/releases/tag/v0.9.0)

```sh
npm install ./frame-sdk-0.9.0.tgz
python3 -m pip install ./tangerg_frame-0.9.0-py3-none-any.whl
```

The tarball includes native, Node, browser and React entries. The wheel requires
Python 3.12 or later and supports unary and streaming calls in both directions
over local stdio on POSIX. [TypeScript SDK guide](https://github.com/Tangerg/frame/blob/v0.9.0/sdk/typescript/README.md) · [Python SDK guide](https://github.com/Tangerg/frame/blob/v0.9.0/sdk/python/README.md)

When upgrading from v0.8.1, move Go imports under `github.com/Tangerg/frame/sdk/go`.
Drain active sessions, settle outstanding work with the original Host, then
upgrade the Host, Runner and SDKs together. Regenerate clients, rebuild affected
plugins and start with a fresh development database. [Upgrade guide](docs/architecture.md#upgrading-a-host-and-its-sdks)

## Repository

| Responsibility | Physical owner |
| --- | --- |
| Callable contract semantics and structured resource lifetimes | [Go SDK](sdk/go), imported as `github.com/Tangerg/frame/sdk/go` with package name `frame` |
| Plugin installation, contracts, selection, exact binding and admission | `sdk/go/host/` |
| JSON/schema admission, Go codec models and SHA-256 identities | `sdk/go/value/` |
| Pure calling-owner identity, provenance, concrete targets and refusal values | `sdk/go/call/`; contains no execution, authorization or receipt ownership |
| Published contract projections for Go and TypeScript | `sdk/go/contractgen/` |
| Go process SDK | [Portable units and duplex sessions](sdk/go/process/WIRE.md), imported as `github.com/Tangerg/frame/sdk/go/process` |
| Managed local execution | `sdk/go/managed/` for supervised process execution, `internal/runner/` for child ownership, `sdk/go/mcp/` for optional MCP interoperability |
| Browser execution and its control messages | `sdk/go/browser/` for the Go bridge and DTOs, `sdk/typescript/src/browser/` for the browser runtime |
| Artifact distribution and durable evidence | `sdk/go/distribution/` and `sdk/go/sqlite/` |
| TypeScript consumption | `sdk/typescript/`, published as `@frame/sdk` with subpath imports |
| Python consumption | `sdk/python/`, packaged as `tangerg-frame` with the `frame_sdk` import; semantic profiles are generated from their Go owners |
| Authenticated remote sessions | `sdk/go/remote/` owns TLS credentials and authentication; `process.Connect` owns the transferred channel and wire conversation |
| Executables | [Framework commands](cmd) provide project tooling, child supervision and the development loop. [Installable example commands](examples/cmd) are `authorhost`, `buildcheck`, `document` and `remote-inspector`. |

[Architecture](docs/architecture.md) · [Host and SDK upgrades](docs/architecture.md#upgrading-a-host-and-its-sdks) · [Original design proposal (PDF)](docs/Frame-Framework-Proposal-ZH.pdf) · [Original proposal source](docs/Frame-Framework-Proposal-ZH.md) · [Development and verification](DEVELOPMENT.md) · [Code rules](AGENTS.md)

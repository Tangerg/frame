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

The indexer receives a document-scoped reader and writer, starts only after activation and stops through its original instance.

## Where to start

| Role | Code | Contract |
| --- | --- | --- |
| Native plugin author | [Typed importer and exports](examples/authoring/native/plugins.go) | Declare slots once, obtain the approved values during setup, bind each implementation once. |
| Host author | [Build/check engine](examples/buildcheck/engine.go) | Select from a common snapshot, capture the choices, borrow members within one protected access. |
| Process author | [Node unit](examples/document-indexer/index.mjs) and [Go host](examples/document-indexer/main.go) | Local duplex stdio supports exact session handles, cancellation and backpressured streaming. |
| Local plugin development | [Development workflow](examples/authoring/development/README.md) | Build an isolated browser candidate, commit through the original Host record and join the retired Realm. |
| Remote service integrator | [Authenticated connection](runtime/remote/README.md) | Configure exact targets with separate mTLS credentials and retain the original peer for each admitted session. |
| MCP host integrator | [Tools, text resources and prompts](runtime/mcp/README.md) | Bind approved operations through managed stdio or a configured HTTPS session. |
| Browser and React author | [Browser exercise](examples/authoring/browser) · [Component hook](sdk/typescript/src/react/README.md) · [Host adapter](runtime/typescript/src/react/README.md) | Native objects remain in their original realm and are held for the duration of their use. |
| Wasm author | [Transforms and WASI commands](runtime/wasm/README.md) | Expose one portable query through a bounded, isolated WebAssembly guest. |
| Distribution or operations | [Archive tools](cmd/frame/README.md) · [Archive format](runtime/distribution/README.md) · [Runner](internal/runner/README.md) · [SQLite](runtime/sqlite/README.md) | Content identity, installation authority, real process exit and business settlement have separate owners. |

Create and run a standalone native word-count plugin against this checkout:

```sh
frame_checkout="$(pwd)"
go run ./cmd/frame new --out ../word-count --module example.org/word-count
cd ../word-count
go mod edit -replace "github.com/Tangerg/frame=$frame_checkout"
go mod tidy
go test -race ./...
```

The generated test installs the plugin in a Host and calls its typed service.
A released `frame new` pins its own SDK version and needs no replacement.

## Install a release

```sh
go get github.com/Tangerg/frame/sdk/go@latest
go install github.com/Tangerg/frame/cmd/frame@latest
go install github.com/Tangerg/frame/cmd/frame-runner@latest
go install github.com/Tangerg/frame/cmd/framedev@latest
```

Download the npm archives from a [release](https://github.com/Tangerg/frame/releases/latest).
Plugin authors install `./frame-sdk-<version>.tgz`. Browser hosts install that SDK
together with `./frame-runtime-<version>.tgz` from the same release.
Follow the [upgrade procedure](docs/architecture.md#upgrades) for persistent data.

## Repository

Plugin authors use [the Go SDK](sdk/go) for declarations, calls, resource
lifetimes and process servers. Applications use [the Host](runtime/host)
and choose execution and storage adapters from [runtime](runtime).
See [Go imports and migration](docs/architecture.md#go-author-and-host-boundaries)
and the [commands](cmd). The npm workspace provides the
[TypeScript SDK](sdk/typescript) for plugin authors and the
[TypeScript runtime](runtime/typescript) for browser hosts. [Installable example commands](examples/cmd) are `authorhost`,
`buildcheck`, `document` and `remote-inspector`.

[Architecture](docs/architecture.md) · [Original design proposal (PDF)](docs/Frame-Framework-Proposal-ZH.pdf) · [Original proposal source](docs/Frame-Framework-Proposal-ZH.md) · [Development and verification](DEVELOPMENT.md) · [Code rules](AGENTS.md)
